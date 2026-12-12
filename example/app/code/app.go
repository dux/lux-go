// Package code is the example lux app: shared todo lists. Users sign in through AuthCog; the UI
// in public/ talks to the JSON API only. It uses every lux feature, so it doubles as a starter.
package code

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dux/lux-go/lux"
	"github.com/uptrace/bun"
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
	bun.BaseModel `bun:"table:users"`
	lux.Record
	Name           string `bun:"name" lux:"max=100" doc:"display name"`
	Email          string `bun:"email" lux:"required,email,unique,readonly"`
	Avatar         string `bun:"avatar" doc:"avatar image URL"`
	Provider       string `bun:"provider" lux:"readonly"` // google, github, ... as AuthCog reports it
	SessionVersion int    `bun:"session_version" lux:"readonly"`
}

// UserJSON is a user's short export, also how lists and todos nest users.
type UserJSON struct {
	Ref    string `json:"ref"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Avatar string `json:"avatar"`
}

type UserFullJSON struct {
	UserJSON
	Provider  string `json:"provider"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func (u *User) small() UserJSON {
	return UserJSON{Ref: u.Ref, Name: u.Name, Email: u.Email, Avatar: u.Avatar}
}

func (u *User) Short(*lux.Ctx) (any, error) { return u.small(), nil }

func (u *User) Full(*lux.Ctx) (any, error) {
	return UserFullJSON{UserJSON: u.small(), Provider: u.Provider, CreatedAt: u.CreatedAt.Unix(), UpdatedAt: u.UpdatedAt.Unix()}, nil
}

// people loads users by ref as their short exports (lux.Load: row cache, one query for the
// misses); users that are gone are missing from the map.
func people(c *lux.Ctx, refs ...string) (map[string]UserJSON, error) {
	users, err := lux.Load[User](c, refs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]UserJSON, len(users))
	for ref, u := range users {
		out[ref] = u.small()
	}
	return out, nil
}

// person is ref's short export, nil (JSON null) when the user is gone.
func person(users map[string]UserJSON, ref string) *UserJSON {
	if u, ok := users[ref]; ok {
		return &u
	}
	return nil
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
	bun.BaseModel `bun:"table:lists"`
	lux.Record
	Name       string   `bun:"name" lux:"required,min=2,max=80" doc:"list name"`
	MemberRefs []string `bun:"member_refs,array" lux:"index" doc:"refs of the users the list is shared with"`
}

type ListJSON struct {
	Ref     string     `json:"ref"`
	Name    string     `json:"name"`
	Owner   *UserJSON  `json:"owner"`
	Members []UserJSON `json:"members"`
}

type ListFullJSON struct {
	ListJSON
	CreatedAt int64      `json:"created_at"`
	UpdatedAt int64      `json:"updated_at"`
	Todos     []TodoJSON `json:"todos"`
}

func (l *List) small(users map[string]UserJSON) ListJSON {
	out := ListJSON{Ref: l.Ref, Name: l.Name, Owner: person(users, l.CreatorRef), Members: []UserJSON{}}
	for _, ref := range l.MemberRefs {
		if u, ok := users[ref]; ok {
			out.Members = append(out.Members, u)
		}
	}
	return out
}

func (l *List) Short(c *lux.Ctx) (any, error) {
	users, err := people(c, append([]string{l.CreatorRef}, l.MemberRefs...)...)
	if err != nil {
		return nil, err
	}
	return l.small(users), nil
}

// Full carries every todo, newest first. The todo rows are cached with lux.Cached
// (Todo.Invalidates drops them on every todo write); the people are attached on every call from
// the row cache, so a renamed user shows at once.
func (l *List) Full(c *lux.Ctx) (any, error) {
	refs := append([]string{l.CreatorRef}, l.MemberRefs...)
	todos, err := lux.Cached(c, "list/todos", []lux.Model{l}, func(ctx context.Context) ([]*Todo, error) {
		var todos []*Todo
		err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", l.Ref).OrderExpr("created_at DESC, ref DESC").Scan(ctx)
		return todos, err
	})
	if err != nil {
		return nil, err
	}
	for _, t := range todos {
		refs = append(refs, t.CreatorRef)
	}
	users, err := people(c, refs...)
	if err != nil {
		return nil, err
	}
	out := ListFullJSON{ListJSON: l.small(users), CreatedAt: l.CreatedAt.Unix(), UpdatedAt: l.UpdatedAt.Unix(), Todos: make([]TodoJSON, 0, len(todos))}
	for _, t := range todos {
		out.Todos = append(out.Todos, t.small(users))
	}
	return out, nil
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
func (*List) Scope(c *lux.Ctx, q *bun.SelectQuery) *bun.SelectQuery {
	return q.Where("creator_ref = ? OR ? = ANY(member_refs)", c.UserRef(), c.UserRef())
}

type Todo struct {
	bun.BaseModel `bun:"table:todos"`
	lux.Record
	ListRef string     `bun:"list_ref" lux:"required,index" doc:"ref of the list"`
	Title   string     `bun:"title" lux:"required,max=200" doc:"what to do"`
	Done    bool       `bun:"done" doc:"checked off"`
	DueAt   *time.Time `bun:"due_at" doc:"due date as an RFC 3339 time, or null for none"`
}

type TodoJSON struct {
	Ref       string    `json:"ref"`
	Title     string    `json:"title"`
	Done      bool      `json:"done"`
	DueAt     *int64    `json:"due_at"`
	ListRef   string    `json:"list_ref"`
	UpdatedAt int64     `json:"updated_at"`
	Creator   *UserJSON `json:"creator"`
}

type TodoFullJSON struct {
	TodoJSON
	CreatedAt int64 `json:"created_at"`
}

func (t *Todo) small(users map[string]UserJSON) TodoJSON {
	return TodoJSON{Ref: t.Ref, Title: t.Title, Done: t.Done, DueAt: unix(t.DueAt), ListRef: t.ListRef, UpdatedAt: t.UpdatedAt.Unix(), Creator: person(users, t.CreatorRef)}
}

func (t *Todo) Short(c *lux.Ctx) (any, error) {
	users, err := people(c, t.CreatorRef)
	if err != nil {
		return nil, err
	}
	return t.small(users), nil
}

func (t *Todo) Full(c *lux.Ctx) (any, error) {
	users, err := people(c, t.CreatorRef)
	if err != nil {
		return nil, err
	}
	return TodoFullJSON{TodoJSON: t.small(users), CreatedAt: t.CreatedAt.Unix()}, nil
}

// Invalidates makes Todo a lux.Invalidator: a list caches its todo rows (List.Full), so every
// todo create, update and delete drops that list's entry.
func (t *Todo) Invalidates() []lux.Key { return []lux.Key{lux.KeyOf[List](t.ListRef)} }

// unix is t as Unix seconds, nil when unset. Exports send times as Unix seconds; the UI converts.
func unix(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	s := t.Unix()
	return &s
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
	n, err := c.DB().NewSelect().Model((*Todo)(nil)).
		Where("list_ref = ?", t.ListRef).Where("ref <> ?", t.Ref).
		Count(c.Context())
	if err != nil {
		return err
	}
	if n >= int64(limit) {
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

// debugExport loads one object with its Read policy and returns both of its exports.
func debugExport[T any, PT interface {
	*T
	lux.Model
}](c *lux.Ctx, ref string) (any, error) {
	obj, err := lux.Find[T, PT](c, ref)
	if err != nil {
		return nil, err
	}
	short, err := lux.Short(c, obj)
	if err != nil {
		return nil, err
	}
	full, err := lux.Full(c, obj)
	if err != nil {
		return nil, err
	}
	return map[string]any{"short": short, "full": full}, nil
}

// Main is bin/example: lux's serve, migrate, seed and help.
func Main() { lux.Main(boot) }

func boot() (*lux.App, error) {
	app, err := lux.New(&cfg)
	if err != nil {
		return nil, err
	}
	lux.Register[User](app, "user", lux.Only("show", "update"))
	// list/delete is custom below: it deletes the todos too
	lux.Register[List](app, "list", lux.Only("show", "create", "update", "list"))
	lux.Register[Todo](app, "todo", lux.Only("show", "create", "update", "delete"))
	lux.UseUsers[User](app, signIn)

	registerActions(app)
	registerRoutes(app)
	registerJobs(app)

	app.OnSeed(seed)
	// development seeds on every start, so `bin/example` opens a working app
	app.OnServe(func(ctx context.Context, app *lux.App) error {
		if !cfg.Dev() {
			return nil
		}
		return app.Seed(ctx)
	})
	return app, nil
}

func registerActions(app *lux.App) {
	if cfg.Dev() {
		lux.API(app, lux.Spec{Name: "debug/export", Summary: "Development only: the short and the full export of one object, for the UI's debug panel."}, func(c *lux.Ctx, p debugParams) (any, error) {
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

	// the static index.html has no CSRF meta tag, so its first call fetches the token here: exempt,
	// and harmless, since it changes nothing and other sites cannot read the answer
	app.CSRFExempt("/api/app/info")
	lux.API(app, lux.Spec{Name: "app/info", Summary: "What the UI needs before sign-in: the app name, whether dev login is on, the CSRF token, the request's locale and the available ones, and the current user (short export) or null.", Public: true}, func(c *lux.Ctx, _ struct{}) (any, error) {
		info := map[string]any{"name": c.Var["app_name"], "dev": cfg.Dev(), "sign_in": cfg.Auth.Path, "csrf": c.CSRF(), "locale": c.Locale(), "locales": cfg.Locale.Available, "user": nil}
		if u := lux.CurrentUser[User](c); u != nil {
			short, err := lux.Short(c, u)
			if err != nil {
				return nil, err
			}
			info["user"] = short
		}
		return info, nil
	})

	lux.API(app, lux.Spec{Name: "list/check_all", Summary: "Checks off every open todo of a list with one SQL update; returns the changed todos (short exports)."}, func(c *lux.Ctx, p refParams) (any, error) {
		list, err := lux.Find[List](c, p.Ref)
		if err != nil {
			return nil, err
		}
		if err := lux.Authorize(c, list, lux.Update); err != nil {
			return nil, err
		}
		var refs []string
		_, err = c.DB().NewUpdate().Model((*Todo)(nil)).
			Set("done = true").Set("updated_at = now()").
			Where("list_ref = ?", list.Ref).Where("NOT done").
			Returning("ref").Exec(c.Context(), &refs)
		if err != nil {
			return nil, err
		}
		// a bulk Bun update skips lux: drop the list's cached todos by hand
		if err := lux.Invalidate[List](c.App, list.Ref); err != nil {
			return nil, err
		}
		todos := []*Todo{}
		if len(refs) > 0 {
			err = c.DB().NewSelect().Model(&todos).Where("ref IN (?)", bun.List(refs)).Order("created_at DESC").Scan(c.Context())
			if err != nil {
				return nil, err
			}
		}
		return lux.ShortList(c, todos)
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
			var done []*Todo
			err = c.DB().NewSelect().Model(&done).Where("list_ref = ?", list.Ref).Where("done").Scan(c.Context())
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
			var todos []*Todo
			if err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", list.Ref).Scan(c.Context()); err != nil {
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
		return lux.Full(c, list)
	})
}

func registerRoutes(app *lux.App) {
	// every request, the UI's API calls and server pages alike, gets these in c.Var;
	// lux adds current_user itself
	app.Before(func(c *lux.Ctx) error {
		c.Var["app_name"] = "Todos"
		c.Var["dev"] = cfg.Dev()
		return nil
	})

	app.Get("/about", func(c *lux.Ctx) error {
		c.Var["title"] = c.T("about.title")
		return c.Render("main/about")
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
		var todos []*Todo
		if err := c.DB().NewSelect().Model(&todos).Where("list_ref = ?", list.Ref).Order("created_at").Scan(c.Context()); err != nil {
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

	app.Get("/debug/cache", func(c *lux.Ctx) error {
		if !cfg.Dev() {
			return lux.NotFound("not found")
		}
		return c.JSON(http.StatusOK, c.App.RowCache().Stats())
	})
}

// seed creates the dev user with two lists, one shared with a second user, so
// `?uref=dev@example.com` opens a working app. It does nothing once the dev user has a list.
func seed(ctx context.Context, app *lux.App) error {
	sys := lux.AsSystem(app.NewCtx(ctx))
	dev, err := signIn(sys, lux.Profile{Email: "dev@example.com", Name: "Dev User", Provider: "dev"})
	if err != nil {
		return err
	}
	started, err := sys.DB().NewSelect().Model((*List)(nil)).Where("creator_ref = ?", dev.Ref).Exists(ctx)
	if err != nil || started {
		return err
	}
	ana, err := signIn(sys, lux.Profile{Email: "ana@example.com", Name: "Ana Friend", Provider: "dev"})
	if err != nil {
		return err
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	soon, overdue := day.AddDate(0, 0, 2), day.AddDate(0, 0, -1)
	lists := []struct {
		list  List
		todos []Todo
	}{
		{List{Name: "Getting started"}, []Todo{
			{Title: "Turn on Debug and open { } on any object"},
			{Title: "Check this one off", Done: true},
			{Title: "Read the API guide at /api", DueAt: &soon},
		}},
		{List{Name: "Groceries", MemberRefs: []string{ana.Ref}}, []Todo{
			{Title: "Milk", Done: true},
			{Title: "Coffee beans"},
			{Title: "Bread for the weekend", DueAt: &overdue},
		}},
	}
	return lux.Tx(lux.AsUser(app.NewCtx(ctx), dev), func(c *lux.Ctx) error {
		for _, l := range lists {
			list := l.list
			if err := c.Create(&list); err != nil {
				return err
			}
			// newest first on screen, so the last one created shows on top
			for _, todo := range l.todos {
				todo.ListRef = list.Ref
				if err := c.Create(&todo); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
