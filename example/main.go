// Example lux app: shared todo lists. Users sign in through AuthCog; the UI in public/ talks to
// the JSON API only. It uses every lux feature, so it doubles as a starter.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dux/lux-go/lux"
	"github.com/jackc/pgx/v5"
)

// AppConfig adds the app's own keys to the lux config (config/config.yaml).
type AppConfig struct {
	lux.Config `yaml:",inline"`
	Todo       struct {
		MaxPerList int `yaml:"max_per_list"` // 0 = no limit
	} `yaml:"todo"`
}

var cfg AppConfig

type User struct {
	lux.Record
	Name           string `db:"name" lux:"max=100" doc:"display name"`
	Email          string `db:"email" lux:"required,email,unique,readonly"`
	Avatar         string `db:"avatar" doc:"avatar image URL"`
	Provider       string `db:"provider" lux:"readonly"` // google, github, ... as AuthCog reports it
	SessionVersion int    `db:"session_version" lux:"readonly"`
}

func (u *User) Export(e *lux.Export) {
	e.Set("name", u.Name)
	e.Set("email", u.Email)
	e.Set("avatar", u.Avatar)
	if e.Full {
		e.Set("provider", u.Provider)
		e.Set("created_at", u.CreatedAt.Unix())
		e.Set("updated_at", u.UpdatedAt.Unix())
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
	Name       string   `db:"name" lux:"required,min=2,max=80" doc:"list name"`
	MemberRefs []string `db:"member_refs" lux:"index" doc:"refs of the users the list is shared with"`
}

func (l *List) Export(e *lux.Export) {
	e.Set("name", l.Name)
	lux.Ref[User](e, "owner", l.CreatorRef)
	lux.Refs[User](e, "members", l.MemberRefs)
	if e.Full {
		e.Set("created_at", l.CreatedAt.Unix())
		e.Set("updated_at", l.UpdatedAt.Unix())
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
	case slices.Contains(l.MemberRefs, me):
		return nil
	}
	return lux.Forbidden("not your list")
}

// Scope turns on the generated list/list: lists I own or that are shared with me.
func (*List) Scope(c *lux.Ctx) (string, []any) {
	return "creator_ref = $1 OR $1 = ANY(member_refs)", []any{c.UserRef()}
}

type Todo struct {
	lux.Record
	ListRef string     `db:"list_ref" lux:"required,index" doc:"ref of the list"`
	Title   string     `db:"title" lux:"required,max=200" doc:"what to do"`
	Done    bool       `db:"done" doc:"checked off"`
	DueAt   *time.Time `db:"due_at" doc:"due date as an RFC 3339 time; omit for none"`
}

func (t *Todo) Export(e *lux.Export) {
	e.Set("title", t.Title)
	e.Set("done", t.Done)
	e.Set("due_at", unix(t.DueAt))
	e.Set("list_ref", t.ListRef)
	e.Set("updated_at", t.UpdatedAt.Unix())
	lux.Ref[User](e, "creator", t.CreatorRef)
	if e.Full {
		e.Set("created_at", t.CreatedAt.Unix())
	}
}

// unix is t as Unix seconds, nil when unset. Exports send times as Unix seconds; the UI converts.
func unix(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

// Can lets anyone who can read the list do anything with its todos.
func (t *Todo) Can(c *lux.Ctx, _ lux.Action) error {
	_, err := lux.Find[List](c, t.ListRef)
	return err
}

// Validate keeps a list under todo.max_per_list (lux.Validator, run on create and update).
func (t *Todo) Validate(c *lux.Ctx) error {
	limit := cfg.Todo.MaxPerList
	if limit <= 0 {
		return nil
	}
	var n int
	err := c.App.DB().QueryRow(c.Context(), "SELECT count(*) FROM todos WHERE list_ref = $1 AND ref <> $2", t.ListRef, t.Ref).Scan(&n)
	if err != nil {
		return err
	}
	if n >= limit {
		return lux.InvalidField("list_ref", fmt.Sprintf("list is full (max %d todos)", limit))
	}
	return nil
}

// signIn runs as system after every AuthCog sign-in: it creates the user on the first one and
// refreshes the avatar and provider later. A name the user changed is kept.
func signIn(c *lux.Ctx, p lux.Profile) (*User, error) {
	u, err := lux.FindBy[User](c, "email", p.Email)
	var e *lux.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		u = &User{Name: p.Name, Email: p.Email, Avatar: p.Avatar, Provider: p.Provider}
		return u, c.Create(u)
	}
	if err != nil {
		return nil, err
	}
	if u.Avatar == p.Avatar && u.Provider == p.Provider && (u.Name != "" || p.Name == "") {
		return u, nil
	}
	u.Avatar, u.Provider = p.Avatar, p.Provider
	if u.Name == "" {
		u.Name = p.Name
	}
	return u, c.Update(u)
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

type debugParams struct {
	Model string `json:"model" lux:"required" doc:"user, list or todo"`
	Ref   string `json:"ref" lux:"required" doc:"ref of the object"`
}

// debugExport loads one object with its Read policy and returns both exports.
func debugExport[T any, PT interface {
	*T
	lux.Model
}](c *lux.Ctx, ref string) (any, error) {
	obj, err := lux.Find[T, PT](c, ref)
	if err != nil {
		return nil, err
	}
	return map[string]lux.Exported{"small": c.Export(obj), "full": c.ExportFull(obj)}, nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("example", "err", err)
		os.Exit(1)
	}
}

func run() error {
	app, err := lux.New(&cfg)
	if err != nil {
		return err
	}
	lux.Register[User](app, "user", "users", lux.Only("show", "update"))
	// list/delete is custom below: it deletes the todos too
	lux.Register[List](app, "list", "lists", lux.Only("show", "create", "update", "list"))
	lux.Register[Todo](app, "todo", "todos", lux.Only("show", "create", "update", "delete"))
	lux.UseUsers[User](app, signIn)

	registerActions(app)
	registerRoutes(app)

	if cfg.Dev() {
		if err := seed(app); err != nil {
			return err
		}
	}
	return app.Run()
}

func registerActions(app *lux.App) {
	if cfg.Dev() {
		lux.API(app, lux.Spec{Name: "debug/export", Summary: "Development only: the small and the full export of one object, for the UI's debug panel."}, func(c *lux.Ctx, p debugParams) (any, error) {
			switch p.Model {
			case "user":
				return debugExport[User](c, p.Ref)
			case "list":
				return debugExport[List](c, p.Ref)
			case "todo":
				return debugExport[Todo](c, p.Ref)
			}
			return nil, lux.InvalidField("model", "must be user, list or todo")
		})
	}

	lux.API(app, lux.Spec{Name: "app/info", Summary: "What the UI needs before sign-in: the app name, whether dev login is on, and the current user (small export) or null.", Public: true}, func(c *lux.Ctx, _ struct{}) (any, error) {
		info := map[string]any{"name": c.Var["app_name"], "dev": cfg.Dev(), "sign_in": cfg.Auth.Path, "user": nil}
		if u := lux.CurrentUser[User](c); u != nil {
			info["user"] = c.Export(u)
		}
		return info, nil
	})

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

	lux.API(app, lux.Spec{Name: "list/check_all", Summary: "Checks off every open todo of a list with one SQL update; returns the changed todos (small exports)."}, func(c *lux.Ctx, p refParams) (any, error) {
		list, err := lux.Find[List](c, p.Ref)
		if err != nil {
			return nil, err
		}
		if err := lux.Authorize(c, list, lux.Update); err != nil {
			return nil, err
		}
		// raw SQL skips lux, so the changed todos are invalidated by hand
		rows, err := c.App.DB().Query(c.Context(), "UPDATE todos SET done = true, updated_at = now() WHERE list_ref = $1 AND NOT done RETURNING ref", list.Ref)
		if err != nil {
			return nil, err
		}
		refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if err := lux.Invalidate[Todo](c.App, ref); err != nil {
				return nil, err
			}
		}
		todos, err := lux.Select[Todo](c, "WHERE ref = ANY($1) ORDER BY created_at DESC", refs)
		if err != nil {
			return nil, err
		}
		return lux.ExportList(c, todos, false), nil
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
		member, err := lux.FindBy[User](c, "email", strings.ToLower(strings.TrimSpace(p.Email)))
		if err != nil {
			return nil, lux.InvalidField("email", "has not signed in yet")
		}
		if member.Ref == list.CreatorRef {
			return nil, lux.Invalid(member.Name + " owns this list")
		}
		if !slices.Contains(list.MemberRefs, member.Ref) {
			list.MemberRefs = append(list.MemberRefs, member.Ref)
			if err := c.Update(list); err != nil {
				return nil, err
			}
		}
		return c.ExportFull(list), nil
	})
}

//go:embed views
var viewsFS embed.FS

// page is the layout with views/<name>.html defining its "content" block.
func page(name string) *template.Template {
	layout := template.Must(template.ParseFS(viewsFS, "views/layout.html"))
	return template.Must(layout.ParseFS(viewsFS, "views/"+name+".html"))
}

func registerRoutes(app *lux.App) {
	// every request, the UI's API calls and server pages alike, gets these in c.Var;
	// lux adds current_user itself
	app.Before(func(c *lux.Ctx) error {
		c.Var["app_name"] = "Todos"
		c.Var["dev"] = cfg.Dev()
		return nil
	})

	about := page("about")
	app.Get("/about", func(c *lux.Ctx) error {
		c.Var["title"] = "About"
		return c.HTML(http.StatusOK, about)
	})

	// a shareable link to a list; guests sign in first and come back here
	app.Get("/l/{ref}", func(c *lux.Ctx) error {
		ref := c.Param("ref")
		if lux.CurrentUser[User](c) == nil {
			return c.Redirect(cfg.Auth.Path + "?redirect_to=" + url.QueryEscape("/l/"+ref))
		}
		list, err := lux.Find[List](c, ref)
		if err != nil {
			return err
		}
		return c.Redirect("/#" + list.Ref)
	})

	app.Get("/lists/{ref}/text", func(c *lux.Ctx) error {
		if lux.CurrentUser[User](c) == nil {
			return lux.Unauthorized("log in first")
		}
		list, err := lux.Find[List](c, c.Param("ref"))
		if err != nil {
			return err
		}
		todos, err := lux.Select[Todo](c, "WHERE list_ref = $1 ORDER BY created_at", list.Ref)
		if err != nil {
			return err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n\n", list.Name)
		for _, t := range todos {
			mark := " "
			if t.Done {
				mark = "x"
			}
			fmt.Fprintf(&b, "[%s] %s", mark, t.Title)
			if t.DueAt != nil {
				fmt.Fprintf(&b, " (due %s)", t.DueAt.Format("2006-01-02"))
			}
			b.WriteString("\n")
		}
		return c.Text(http.StatusOK, b.String())
	})

	// a plain form post, so logging out works without JavaScript
	app.Post("/logout", func(c *lux.Ctx) error {
		c.Logout()
		return c.Redirect("/")
	})

	app.Handle("GET /debug/cache", func(c *lux.Ctx) error {
		if !cfg.Dev() {
			return lux.NotFound("not found")
		}
		return c.JSON(http.StatusOK, c.App.Cache().Stats())
	})
}

// seed creates the dev user and a first list, so `?uref=dev@example.com` opens a working app.
func seed(app *lux.App) error {
	ctx := context.Background()
	if err := app.Migrate(ctx); err != nil {
		return err
	}
	sys := lux.AsSystem(app.NewCtx(ctx))
	dev, err := signIn(sys, lux.Profile{Email: "dev@example.com", Name: "Dev User", Provider: "dev"})
	if err != nil {
		return err
	}
	lists, err := lux.Select[List](sys, "WHERE creator_ref = $1 LIMIT 1", dev.Ref)
	if err != nil || len(lists) > 0 {
		return err
	}
	due := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2)
	return lux.Tx(lux.AsUser(app.NewCtx(ctx), dev), func(c *lux.Ctx) error {
		list := &List{Name: "Getting started"}
		if err := c.Create(list); err != nil {
			return err
		}
		// newest first on screen, so the last one created shows on top
		for _, todo := range []Todo{
			{Title: "Turn on Debug and open { } on any object"},
			{Title: "Check this one off", Done: true},
			{Title: "Read the API guide at /api", DueAt: &due},
		} {
			todo.ListRef = list.Ref
			if err := c.Create(&todo); err != nil {
				return err
			}
		}
		return nil
	})
}
