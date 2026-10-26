# lux-go - Go web framework: AuthCog, Postgres models, JSON API

Package `lux` (`github.com/dux/lux-go/lux`) gives a Go app AuthCog sign-in, Postgres models with auto-migrate, per-model policies, cached exporters and a POST-only JSON API with generated CRUD and docs.
There is no frontend layer: anything that speaks the JSON API works.
A complete app, shared todo lists with a Fez UI, is in `./example` (see [Example](#example)).

| Path | What |
| --- | --- |
| `lux/` | the library (`import "github.com/dux/lux-go/lux"`) |
| `lux/cache/` | the byte-bounded LRU cache behind every export |
| `lux/internal/testdb/` | per-test Postgres schemas |
| `example/` | the todo app |

## Quick start

```go
import "github.com/dux/lux-go/lux"

type AppConfig struct {
	lux.Config `yaml:",inline"`
}

var cfg AppConfig
app, err := lux.New(&cfg) // reads ./config/config.yaml, connects to Postgres
lux.Register[User](app, "user", "users")
lux.Register[Project](app, "project", "projects")
lux.UseUsers[User](app, findOrCreateUser)
err = app.Run() // migrate, serve, graceful shutdown on SIGINT/SIGTERM
```

## Config

`./config/config.yaml` has a `default:` section, deep-merged with the section named by `LUX_ENV` (`development` by default, or `production`, `test`).
Maps merge per key, other values replace, and an explicit `~` clears a key.
Unknown keys fail with the file line and a spelling hint.
Env `PORT`, `SECRET` and `DB_URL` override the file.

| key | default |
| --- | --- |
| `host` | required, public base URL |
| `secret` | required, at least 32 bytes |
| `listen` | `:3000` |
| `static` | off; a dir to serve at `GET /` |
| `db.url` | required |
| `db.migrate` | `true` |
| `db.max_conns` | `10` |
| `db.statement_timeout` | `30s`; `0` = none |
| `cache.max_mb` | `50`, at least `1` |
| `cache.ttl` | `1h` |
| `auth.realm` | `auth.authcog.com` |
| `auth.path` | `/authcog` |
| `auth.hosts` | hostname of `host` and its subdomains |
| `auth.cookie` | `lux_session` |
| `auth.session_ttl` | `720h` |
| `api.docs` | `true` |

## Models

A model embeds `lux.Record` (`ref`, `created_at`, `updated_at`, `creator_ref`) and implements `Export` and `Can`.
Every exported field needs a `db` tag; `lux:"required,unique,index,email,readonly,min=N,max=N"` adds rules, `doc:"..."` documents the API param.
A pointer field is nullable; every other field is `NOT NULL` with a default.

```go
type Project struct {
	lux.Record
	Name     string `db:"name" lux:"required,max=100" doc:"project name"`
	OwnerRef string `db:"owner_ref" lux:"required"`
}
```

Migrate creates tables, adds missing columns and creates indexes.
It never drops columns or changes types; a column the model lacks is logged.

Data access: `lux.Find[T](c, ref)`, `lux.FindBy[T](c, column, value)`, `lux.Select[T](c, "WHERE ...", args...)`, `c.Create(obj)`, `c.Update(obj)`, `c.Delete(obj)`.
`c.Update` needs a loaded object: it only writes when the row's `updated_at` still matches, else it fails with a 409 `conflict`.
After a raw SQL write through `app.DB()`, call `lux.Invalidate[T](app, ref)`.

`lux.Tx(c, func(c *lux.Ctx) error)` runs everything done with the inner `c` in one transaction; a nested `Tx` is a savepoint.
Cache entries of the objects written inside drop when the outer transaction ends, committed or not.

`lux.Page[T](c, where, args, limit, cursor)` returns one page, newest first, and the next cursor; `lux.ExportPage` exports it as `{items, next}`.

## Policies

`Can(c, action)` answers `lux.Read`, `lux.Create`, `lux.Update` and `lux.Delete`.
`Find` checks Read, `Create` checks Create, the generated update checks Update before and after assigning params, `Delete` checks Delete.
`Select` checks nothing: its query scopes the list.
`lux.AsSystem(c)` skips policies, for seeds, jobs and the sign-in callback; `app.NewCtx(ctx)` gives a context outside a request.

## Exports

`Export(e)` writes the object's keys after `ref`; `e.Full` is true for the full export.
`lux.Ref[User](e, "owner", p.OwnerRef)` and `lux.Refs` nest other objects, always as their small export.
Each object's export is cached on its own and nested objects are composed at output time, so updating a user changes every cached project that shows it.
Missing nested objects export as `null`; nesting deeper than 3 levels exports `{"ref": ...}`.
Use `c.Export(obj)`, `c.ExportFull(obj)` and `lux.ExportList(c, items, full)`.

Updates and deletes send `pg_notify('lux_cache', ...)`; every running process drops those exports from its in-memory cache.
An export built from an object read before a concurrent update is returned but never cached, so the cache cannot go back to old data.

## API

Every model gets `<name>/show`, `create`, `update` and `delete`, all for logged-in users.
A model with a `Scope(c) (where string, args []any)` method also gets `<name>/list` (`limit`, `cursor`), restricted to the rows the condition selects.
`lux.Register[User](app, "user", "users", lux.Only("show", "update"))` keeps only the named actions.
The generated `update` takes an optional `updated_at`: the version the client edited, compared to the second and refused with `conflict` when the object changed since.
Custom actions take a params struct:

```go
lux.API(app, lux.Spec{Name: "project/mine", Summary: "My projects."}, func(c *lux.Ctx, p struct{}) (any, error) {
	projects, err := lux.Select[Project](c, "WHERE owner_ref = $1", c.UserRef())
	if err != nil {
		return nil, err
	}
	return lux.ExportList(c, projects, false), nil
})
```

Calls are `POST /api/<group>/<action>` with `Content-Type: application/json` and one JSON object as the body; a call without params may send an empty body without a Content-Type.
Answers are `{"ok":true,"data":...}` or `{"ok":false,"error":{"code","message","fields"}}`.
`GET /api` is the guide (HTML in a browser, `?format=md` for markdown) and `GET /api/openapi.json` the OpenAPI 3.1 document.

## Auth

`GET /authcog` sends the browser to AuthCog and finishes the sign-in when it comes back; `redirect_to` picks the page to land on.
The `fromProfile` func given to `UseUsers` finds or creates the user, and `lux.CurrentUser[User](c)` returns it on later requests.
The user model needs ``SessionVersion int `db:"session_version" lux:"readonly"` ``: sessions carry it, and `c.LogoutAll()` bumps it to log the user out on every device.
The session user is loaded through the cache, so a logged-in request normally runs no user query; updating or deleting the user drops that entry in every process.
`auth/me`, `auth/logout` and `auth/logout_all` are built in.
Outside production, requests from localhost may send `Authorization: Bearer <email or ref>`, or open any page with `?uref=<email or ref>`, to act as that user.

## Routes

`app.Get`, `app.Post` and `app.Handle` take Go `ServeMux` patterns and a `func(c *lux.Ctx) error`.
Returning a `*lux.Error` (`lux.NotFound`, `lux.Forbidden`, ...) answers with its status and message.

## Context and server pages

Every handler, action, policy and validator gets the request as `c *lux.Ctx`.
`c.Var` is a per-request `map[string]any` shared by every copy of `c` (`AsSystem`, `AsUser`, `Tx`); lux sets `current_user` (nil for guests) and the app fills the rest.
`app.Before(func(c *lux.Ctx) error)` runs before every request, static files included, once the user is known; an error answers the request.

```go
app.Before(func(c *lux.Ctx) error {
	c.Var["app_name"] = "Todos"
	return nil
})

app.Get("/about", func(c *lux.Ctx) error {
	c.Var["title"] = "About"
	return c.HTML(http.StatusOK, aboutTemplate) // html/template, executed with c as its data
})
```

```html
<title>{{.Var.title}} - {{.Var.app_name}}</title>
{{with .Var.current_user}}{{.Name}} {{.Email}}{{else}}<a href="/authcog">Sign in</a>{{end}}
```

`c.HTML` renders into a buffer first, so a template error is a clean 500, never half a page.

## Example

```sh
createdb lux_go_example
cd example && go run .
```

Open http://lvh.me:3000 and sign in with AuthCog (`auth.authcog.com` accepts `lvh.me` with no setup), or use "Continue as Dev User".
In development the header has a Debug toggle: every user, list and todo then gets a `{ }` button that shows its small and full export and the cache stats.

The UI is [Fez](https://github.com/dux/fez) components loaded from GitHub Pages (`https://dux.github.io/fez/dist/fez.min.js`), no build step: `public/index.html` holds the theme and loads `public/app.js` (API and time helpers) and `public/fez/*.fez` (`todo-app`, `todo-lists`, `todo-list`, `debug-drawer`, `app-toast`).
Exports send times as Unix seconds; the UI converts them with `fromUnix` and sends `updated_at` back as RFC 3339, which the generated `update` compares to the second.
Check the components with `fez compile 'example/public/fez/*.fez'`.

Where each feature is used:

| Feature | In the example |
| --- | --- |
| App config keys | `AppConfig.Todo.MaxPerList` (`todo.max_per_list`), production overrides in `config/config.yaml` |
| Models, tags, nullable fields | `User`, `List`, `Todo`; `due_at *time.Time`, `member_refs []string` with a GIN index |
| Policies, `Authorize` | `Can` on each model; `Todo.Can` defers to the list |
| `Validator` | `Todo.Validate` caps todos per list |
| `Only`, `Scope` | `user` keeps show/update; `list/list` from `List.Scope` |
| AuthCog, `UseUsers`, `CurrentUser` | `signIn` creates or refreshes the user; `app/info`, `/l/{ref}` |
| `LogoutAll`, `Logout` | "Log out everywhere"; `POST /logout` |
| `Tx` | `list/clear_done`, `list/delete`, the seed |
| `Page`, `ExportPage` | `todo/in_list` |
| Raw SQL, `Invalidate`, `ExportList` | `list/check_all` |
| `Ref`, `Refs`, `Export`, `ExportFull` | list owner and members, todo creator, `debug/export` |
| Conflicts | the UI sends `updated_at` on every toggle and rename |
| Routes, `Param`, `Text`, `JSON`, `Redirect` | `/l/{ref}`, `/lists/{ref}/text`, `/debug/cache`, `/logout` |
| `c.Var`, `app.Before`, `c.HTML` | `/about` (`views/`), `app/info` reads `app_name` |
| `AsSystem`, `AsUser`, `NewCtx` | `seed` |
| Static files, docs | `public/` (Fez UI); `/api` (off in production) |

## Development

```sh
make testdb  # createdb lux_go_test
make test
make vet
```

Tests run against local Postgres (`LUX_TEST_DB`, default `postgres:///lux_go_test?host=/tmp`), each in its own schema.
