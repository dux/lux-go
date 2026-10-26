package lux

import (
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

	"github.com/dux/lux-go/lux/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestMain keeps request logs out of test output.
func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

type User struct {
	Record
	Name           string `db:"name"`
	Email          string `db:"email" lux:"required,email,unique"`
	Avatar         string `db:"avatar"`
	SessionVersion int    `db:"session_version" lux:"readonly"`
}

func (u *User) Export(e *Export) {
	e.Set("name", u.Name)
	e.Set("email", u.Email)
	e.Set("avatar", u.Avatar)
	if e.Full {
		e.Set("created_at", u.CreatedAt)
	}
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
	Record
	Name        string `db:"name" lux:"required,max=100" doc:"project name"`
	Description string `db:"description"`
	OwnerRef    string `db:"owner_ref" lux:"required"`
}

func (p *Project) Export(e *Export) {
	e.Set("name", p.Name)
	Ref[User](e, "creator", p.CreatorRef)
	Ref[User](e, "owner", p.OwnerRef)
	if e.Full {
		e.Set("description", p.Description)
	}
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

func (*Project) Scope(c *Ctx) (string, []any) {
	return "creator_ref = $1 OR owner_ref = $1", []any{c.UserRef()}
}

const appYAML = `
default:
  host: http://lvh.me:3000
  secret: 0123456789abcdef0123456789abcdef
  exceptions_log: ~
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
	pc := testdb.Config(t)
	if setup != nil {
		setup(pc)
	}
	app := NewWithPool(&cfg, testdb.Open(t, pc))
	Register[User](app, "user", "users")
	Register[Project](app, "project", "projects")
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

// exportJSON marshals an export and parses it back.
func exportJSON(t *testing.T, x Exported) map[string]any {
	t.Helper()
	b, err := json.Marshal(x)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, string(b))
}

// as is a job context acting as u.
func as(app *App, u *User) *Ctx {
	c := app.NewCtx(context.Background())
	c.userRef = u.Ref
	return c
}
