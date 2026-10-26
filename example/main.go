// Example lux app: shared todo lists. Users sign in through AuthCog; the UI in public/ talks to
// the JSON API only.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"

	lux "github.com/dux/lux-go"
)

type AppConfig struct {
	lux.Config `yaml:",inline"`
}

type User struct {
	lux.Record
	Name           string `db:"name" lux:"max=100" doc:"display name"`
	Email          string `db:"email" lux:"required,email,unique,readonly"`
	Avatar         string `db:"avatar" doc:"avatar image URL"`
	SessionVersion int    `db:"session_version" lux:"readonly"`
}

func (u *User) Export(e *lux.Export) {
	e.Set("name", u.Name)
	e.Set("email", u.Email)
	e.Set("avatar", u.Avatar)
	if e.Full {
		e.Set("created_at", u.CreatedAt)
		e.Set("updated_at", u.UpdatedAt)
	}
}

func (u *User) Can(c *lux.Ctx, a lux.Action) error {
	switch {
	case c.UserRef() == "":
		return lux.Unauthorized("log in first")
	case a == lux.Read:
		return nil
	case a == lux.Update && c.UserRef() == u.Ref:
		return nil
	}
	return lux.Forbidden("you can only change yourself")
}

type List struct {
	lux.Record
	Name       string   `db:"name" lux:"required,max=80" doc:"list name"`
	MemberRefs []string `db:"member_refs" lux:"index" doc:"refs of the users the list is shared with"`
}

func (l *List) Export(e *lux.Export) {
	e.Set("name", l.Name)
	lux.Ref[User](e, "owner", l.CreatorRef)
	lux.Refs[User](e, "members", l.MemberRefs)
	if e.Full {
		e.Set("created_at", l.CreatedAt)
		e.Set("updated_at", l.UpdatedAt)
	}
}

func (l *List) Can(c *lux.Ctx, a lux.Action) error {
	me := c.UserRef()
	switch {
	case me == "":
		return lux.Unauthorized("log in first")
	case a == lux.Create, me == l.CreatorRef:
		return nil
	case a == lux.Delete:
		return lux.Forbidden("only the owner deletes a list")
	}
	for _, ref := range l.MemberRefs {
		if ref == me {
			return nil
		}
	}
	return lux.Forbidden("not your list")
}

// Scope turns on the generated list/list: lists I own or that are shared with me.
func (*List) Scope(c *lux.Ctx) (string, []any) {
	return "creator_ref = $1 OR $1 = ANY(member_refs)", []any{c.UserRef()}
}

type Todo struct {
	lux.Record
	ListRef string `db:"list_ref" lux:"required,index" doc:"ref of the list"`
	Title   string `db:"title" lux:"required,max=200" doc:"what to do"`
	Done    bool   `db:"done" doc:"checked off"`
}

func (t *Todo) Export(e *lux.Export) {
	e.Set("title", t.Title)
	e.Set("done", t.Done)
	e.Set("list_ref", t.ListRef)
	e.Set("updated_at", t.UpdatedAt)
	lux.Ref[User](e, "creator", t.CreatorRef)
	if e.Full {
		e.Set("created_at", t.CreatedAt)
	}
}

// Can lets anyone who can read the list do anything with its todos.
func (t *Todo) Can(c *lux.Ctx, _ lux.Action) error {
	_, err := lux.Find[List](c, t.ListRef)
	return err
}

// findOrCreateUser runs as system after an AuthCog sign-in.
func findOrCreateUser(c *lux.Ctx, p lux.Profile) (*User, error) {
	u, err := lux.FindBy[User](c, "email", p.Email)
	var e *lux.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		u = &User{Name: p.Name, Email: p.Email, Avatar: p.Avatar}
		err = c.Create(u)
	}
	return u, err
}

type todosParams struct {
	ListRef string `json:"list_ref" lux:"required" doc:"ref of the list"`
	Limit   int    `json:"limit" doc:"page size, 1 to 100 (default 50)"`
	Cursor  string `json:"cursor" doc:"next from the previous page"`
}

type refParams struct {
	Ref string `json:"ref" lux:"required" doc:"ref of the list"`
}

type shareParams struct {
	Ref   string `json:"ref" lux:"required" doc:"ref of the list"`
	Email string `json:"email" lux:"required" doc:"email of a user who signed in before"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("example", "err", err)
		os.Exit(1)
	}
}

func run() error {
	var cfg AppConfig
	app, err := lux.New(&cfg)
	if err != nil {
		return err
	}
	lux.Register[User](app, "user", "users", lux.Only("show", "update"))
	// list/delete is custom below: it deletes the todos too
	lux.Register[List](app, "list", "lists", lux.Only("show", "create", "update", "list"))
	lux.Register[Todo](app, "todo", "todos", lux.Only("show", "create", "update", "delete"))
	lux.UseUsers[User](app, findOrCreateUser)

	lux.API(app, lux.Spec{Name: "todo/in_list", Summary: "Todos of one list, newest first (small exports), one page at a time."}, func(c *lux.Ctx, p todosParams) (any, error) {
		if _, err := lux.Find[List](c, p.ListRef); err != nil {
			return nil, err
		}
		todos, next, err := lux.Page[Todo](c, "list_ref = $1", []any{p.ListRef}, p.Limit, p.Cursor)
		if err != nil {
			return nil, err
		}
		return lux.ExportPage(c, todos, next, false), nil
	})

	lux.API(app, lux.Spec{Name: "list/clear_done", Summary: "Deletes the done todos of a list in one transaction; returns how many."}, func(c *lux.Ctx, p refParams) (any, error) {
		deleted := 0
		err := lux.Tx(c, func(c *lux.Ctx) error {
			list, err := lux.Find[List](c, p.Ref)
			if err != nil {
				return err
			}
			if err := lux.Authorize(c, list, lux.Update); err != nil {
				return err
			}
			done, err := lux.Select[Todo](c, "WHERE list_ref = $1 AND done", list.Ref)
			if err != nil {
				return err
			}
			for _, t := range done {
				if err := c.Delete(t); err != nil {
					return err
				}
			}
			deleted = len(done)
			return nil
		})
		return map[string]int{"deleted": deleted}, err
	})

	lux.API(app, lux.Spec{Name: "list/delete", Summary: "Deletes a list and all its todos (owner only)."}, func(c *lux.Ctx, p refParams) (any, error) {
		return nil, lux.Tx(c, func(c *lux.Ctx) error {
			list, err := lux.Find[List](c, p.Ref)
			if err != nil {
				return err
			}
			if err := lux.Authorize(c, list, lux.Delete); err != nil {
				return err
			}
			todos, err := lux.Select[Todo](c, "WHERE list_ref = $1", list.Ref)
			if err != nil {
				return err
			}
			for _, t := range todos {
				if err := c.Delete(t); err != nil {
					return err
				}
			}
			return c.Delete(list)
		})
	})

	lux.API(app, lux.Spec{Name: "list/share", Summary: "Shares a list with a user by email; returns the list (full export)."}, func(c *lux.Ctx, p shareParams) (any, error) {
		list, err := lux.Find[List](c, p.Ref)
		if err != nil {
			return nil, err
		}
		member, err := lux.FindBy[User](c, "email", p.Email)
		if err != nil {
			return nil, lux.InvalidField("email", "has not signed in yet")
		}
		for _, ref := range list.MemberRefs {
			if ref == member.Ref {
				return c.ExportFull(list), nil
			}
		}
		if member.Ref != list.CreatorRef {
			list.MemberRefs = append(list.MemberRefs, member.Ref)
			if err := c.Update(list); err != nil {
				return nil, err
			}
		}
		return c.ExportFull(list), nil
	})

	if cfg.Dev() {
		if err := seed(app); err != nil {
			return err
		}
	}
	return app.Run()
}

// seed creates the dev user and a first list, so `?uref=dev@example.com` opens a working app.
func seed(app *lux.App) error {
	ctx := context.Background()
	if err := app.Migrate(ctx); err != nil {
		return err
	}
	sys := lux.AsSystem(app.NewCtx(ctx))
	dev, err := findOrCreateUser(sys, lux.Profile{Email: "dev@example.com", Name: "Dev User"})
	if err != nil {
		return err
	}
	lists, err := lux.Select[List](sys, "WHERE creator_ref = $1 LIMIT 1", dev.Ref)
	if err != nil || len(lists) > 0 {
		return err
	}
	return lux.Tx(lux.AsUser(app.NewCtx(ctx), dev), func(c *lux.Ctx) error {
		list := &List{Name: "Getting started"}
		if err := c.Create(list); err != nil {
			return err
		}
		// newest first on screen, so the last one created shows on top
		for _, todo := range []Todo{
			{Title: "Clear the done ones with Clear done"},
			{Title: "Check this one off", Done: true},
			{Title: "Read the API guide at /api"},
		} {
			todo.ListRef = list.Ref
			if err := c.Create(&todo); err != nil {
				return err
			}
		}
		return nil
	})
}
