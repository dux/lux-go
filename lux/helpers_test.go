package lux

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dux/lux-go/lux/luxtest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

// TestMain keeps request logs out of test output.
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// testPool is a pool config on a fresh schema of LUX_TEST_DB (bin/test creates the default).
func testPool(t *testing.T) *pgxpool.Config {
	t.Helper()
	return luxtest.Pool(t, cmp.Or(os.Getenv("LUX_TEST_DB"), "postgres:///lux_go_test?host=/tmp"))
}

type User struct {
	bun.BaseModel `bun:"table:users"`
	Record
	Name           string `bun:"name"`
	Email          string `bun:"email" lux:"required,email,unique"`
	Avatar         string `bun:"avatar"`
	SessionVersion int    `bun:"session_version" lux:"readonly"`
}

type testUser struct {
	Ref    string `json:"ref"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Avatar string `json:"avatar"`
}

type testUserFull struct {
	testUser
	CreatedAt time.Time `json:"created_at"`
}

func (u *User) small() *testUser {
	return &testUser{Ref: u.Ref, Name: u.Name, Email: u.Email, Avatar: u.Avatar}
}

func (u *User) Short(*Ctx) (any, error) { return u.small(), nil }

func (u *User) Full(*Ctx) (any, error) {
	return testUserFull{testUser: *u.small(), CreatedAt: u.CreatedAt}, nil
}

func (u *User) Can(c *Ctx, a Action) error {
	switch a {
	case Read:
		if c.UserRef() == "" {
			return Unauthorized("log in first")
		}
		return nil
	case Update:
		if c.UserRef() == u.Ref {
			return nil
		}
		return errors.New("not you")
	}
	return Forbidden("users are created by sign-in")
}

type Project struct {
	bun.BaseModel `bun:"table:projects"`
	Record
	Name        string `bun:"name" lux:"required,max=100" doc:"project name"`
	Description string `bun:"description"`
	OwnerRef    string `bun:"owner_ref" lux:"required"`
}

// Defaults: a project made through project/create starts with a description, a sent "" clears it.
func (p *Project) Defaults() { p.Description = "-" }

type testProject struct {
	Ref     string    `json:"ref"`
	Name    string    `json:"name"`
	Creator *testUser `json:"creator"`
	Owner   *testUser `json:"owner"`
}

type testProjectFull struct {
	testProject
	Description string `json:"description"`
}

func (p *Project) Short(c *Ctx) (any, error) { return p.short(c) }

func (p *Project) Full(c *Ctx) (any, error) {
	out, err := p.short(c)
	if err != nil {
		return nil, err
	}
	return testProjectFull{testProject: out, Description: p.Description}, nil
}

func (p *Project) short(c *Ctx) (testProject, error) {
	out := testProject{Ref: p.Ref, Name: p.Name}
	users, err := Load[User](c, []string{p.CreatorRef, p.OwnerRef})
	if err != nil {
		return out, err
	}
	if u, ok := users[p.CreatorRef]; ok {
		out.Creator = u.small()
	}
	if u, ok := users[p.OwnerRef]; ok {
		out.Owner = u.small()
	}
	return out, nil
}

func (p *Project) Can(c *Ctx, a Action) error {
	if a == Create {
		if c.UserRef() == "" {
			return Unauthorized("log in first")
		}
		return nil
	}
	if c.UserRef() != "" && (c.UserRef() == p.CreatorRef || c.UserRef() == p.OwnerRef) {
		return nil
	}
	return Forbidden("not your project")
}

func (*Project) Scope(c *Ctx, q *bun.SelectQuery) *bun.SelectQuery {
	return q.Where("creator_ref = ? OR owner_ref = ?", c.UserRef(), c.UserRef())
}

const appYAML = `
default:
  host: http://lvh.me:3000
  secret: 0123456789abcdef0123456789abcdef
  exceptions_log: ~
  jobs:
    log: ~
  db:
    url: postgres:///unused
`

// newApp is an app on a fresh schema with User and Project registered and migrated. setup may
// adjust the pool config; register may add more models.
func newApp(t *testing.T, setup func(*pgxpool.Config), register func(*App)) *App {
	t.Helper()
	t.Setenv("LUX_ENV", "test")
	for _, key := range []string{"SECRET", "PORT", "DB_URL"} {
		t.Setenv(key, "")
	}
	var cfg Config
	if err := LoadConfig(&cfg, writeConfig(t, appYAML)); err != nil {
		t.Fatal(err)
	}
	pc := testPool(t)
	if setup != nil {
		setup(pc)
	}
	app := openApp(t, &cfg, pc)
	Register[User](app, "user")
	Register[Project](app, "project")
	UseUsers[User](app, func(c *Ctx, p Profile) (*User, error) {
		u, err := FindBy[User](c, "email", p.Email)
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			u = &User{Name: p.Name, Email: p.Email, Avatar: p.Avatar}
			err = c.Create(u)
		}
		return u, err
	})
	if register != nil {
		register(app)
	}
	if err := app.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return app
}

// openApp builds an app on pc and closes it before the test schema is dropped.
func openApp(t *testing.T, cfg *Config, pc *pgxpool.Config) *App {
	t.Helper()
	app, err := NewWithPoolConfig(cfg, pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return app
}

func system(app *App) *Ctx { return AsSystem(app.NewCtx(context.Background())) }

func createUser(t *testing.T, app *App, email, name string) *User {
	t.Helper()
	u := &User{Email: email, Name: name}
	if err := system(app).Create(u); err != nil {
		t.Fatal(err)
	}
	return u
}

func createProject(t *testing.T, app *App, as *User, name string, owner *User) *Project {
	t.Helper()
	c := app.NewCtx(context.Background())
	c.userRef = as.Ref
	p := &Project{Name: name, OwnerRef: owner.Ref}
	if err := c.Create(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// call POSTs body to /api/<name> from localhost, as the user with that email when as != "".
func call(t *testing.T, app *App, as, name, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/"+name, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	if as != "" {
		req.Header.Set("Authorization", "Bearer "+as)
	}
	return do(app, req)
}

func do(app *App, req *http.Request) (int, string) {
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(body)
}

// decode parses an API response into a generic map.
func decode(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return out
}

// exportJSON marshals an export and parses it back: exportJSON(t)(obj.Short(c)). Go
// forwards a multi-value call only when it is the sole argument, hence the inner func.
func exportJSON(t *testing.T) func(v any, err error) map[string]any {
	return func(v any, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return decode(t, string(b))
	}
}

// as is a job context acting as u.
func as(app *App, u *User) *Ctx {
	c := app.NewCtx(context.Background())
	c.userRef = u.Ref
	return c
}
