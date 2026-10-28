# lux-go - Go web framework: AuthCog, Postgres models, JSON API

Package `lux` (`github.com/dux/lux-go/lux`) gives a Go app AuthCog sign-in, Postgres models with auto-migrate on [Bun](https://bun.uptrace.dev), per-model policies, cached exporters and a POST-only JSON API with generated CRUD and docs.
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
lux.Register[User](app, "user")
lux.Register[Project](app, "project")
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
| `views` | `views`; the dir `c.Render` reads |
| `exceptions_log` | `log/app.exceptions.log`; `~` = off |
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

Models are [Bun](https://bun.uptrace.dev) models: `bun.BaseModel` names the table and `bun` tags name the columns (`[]string` columns need `,array`).
A model also embeds `lux.Record` (`ref`, `created_at`, `updated_at`, `creator_ref`) and implements `Export` and `Can`.
`lux:"required,unique,index,email,readonly,min=N,max=N"` adds rules, `doc:"..."` documents the API param.
A pointer field is nullable; every other field is `NOT NULL` with a default.

```go
type Project struct {
	bun.BaseModel `bun:"table:projects"`
	lux.Record
	Name     string   `bun:"name" lux:"required,max=100" doc:"project name"`
	OwnerRef string   `bun:"owner_ref" lux:"required"`
	Tags     []string `bun:"tags,array" lux:"index"`
}
```

Migrate creates tables, adds missing columns and creates indexes (GIN for arrays and maps).
It never drops columns or changes types; a column the model lacks is logged.

Queries are Bun: `c.DB()` is the database, or the transaction inside `lux.Tx`, and `app.DB()` the `*bun.DB` outside a request.

```go
var todos []*Todo
err := c.DB().NewSelect().Model(&todos).
	Where("list_ref = ?", ref).
	Where("? = ANY(tags)", "urgent").
	Order("created_at DESC").
	Scan(c.Context())
```

Every scan is UTC, and every scanned row carries the cache token taken before its query, so exports built from plain Bun reads are cached safely.
lux adds `lux.Find[T](c, ref)` and `lux.FindBy[T](c, column, value)` (through the cache, with the Read policy), and `c.Create(obj)`, `c.Update(obj)`, `c.Delete(obj)` (refs, timestamps, policies, validation, cache invalidation in every process).
`c.Update` needs a loaded object: it only writes when the row's `updated_at` still matches, else it fails with a 409 `conflict`.
A write done with plain Bun (bulk `NewUpdate`, `NewDelete`) skips all that: call `lux.Invalidate[T](app, ref)` for each changed row, and for each object whose `lux.Cached` entry holds those rows.

`lux.Tx(c, func(c *lux.Ctx) error)` runs everything done with the inner `c` in one transaction; a nested `Tx` is a savepoint.
Cache entries of the objects written inside drop when the outer transaction ends, committed or not.

`lux.Page[T](c, limit, cursor, func(q *bun.SelectQuery) *bun.SelectQuery)` returns one page, newest first, and the next cursor; the function adds the filters (`nil` = every row).

## Policies

`Can(c, action)` answers `lux.Read`, `lux.Create`, `lux.Update` and `lux.Delete`.
`Find` checks Read, `Create` checks Create, the generated update checks Update before and after assigning params, `Delete` checks Delete.
Queries with `c.DB()` and `lux.Page` check nothing: their conditions scope the list.
`lux.AsSystem(c)` skips policies, for seeds, jobs and the sign-in callback; `app.NewCtx(ctx)` gives a context outside a request.

## Exports

`Export(c, full) (any, error)` returns the object as plain Go data that lux encodes as JSON: the small export (lists, nesting) when `full` is false, the full one (show, create, update) when true.
Exports are built on every call; `lux.ExportList(c, items, full)` exports a slice.

`lux.Load[User](c, refs)` returns the objects with those refs, keyed by ref, through the row cache: cached rows are reused and the misses load in one query.
It checks no policy, so use it for objects the caller already sees through the object that nests them (a list's owner and members).

`lux.Cached(c, obj, func(ctx) (V, error))` caches what an export wants cached, keyed by `obj`, as JSON.
The entry drops when `obj` is updated or deleted, and when a model whose `Invalidates() []lux.Key` names `obj` is created, updated or deleted (`lux.KeyOf[List](t.ListRef)`): a todo drops its list's entry, both lists' when it moves.
Writes send `pg_notify('lux_cache', ...)`; every running process drops those entries from its in-memory cache.
A value built from an object read before a concurrent write is returned but never cached, so the cache cannot go back to old data; inside `lux.Tx` nothing is cached.

## API

Every model gets `<name>/show`, `create`, `update` and `delete`, all for logged-in users.
A model with a `Scope(c, q *bun.SelectQuery) *bun.SelectQuery` method also gets `<name>/list` (`limit`, `cursor`), restricted to the rows the scope selects.
`lux.Register[User](app, "user", lux.Only("show", "update"))` keeps only the named actions.
The generated `update` takes an optional `updated_at`: the version the client edited, compared to the second and refused with `conflict` when the object changed since.
In `update`, `null` on a pointer field clears it (`"due_at": null`); everywhere else `null` counts as absent.
Custom actions take a params struct:

```go
lux.API(app, lux.Spec{Name: "project/mine", Summary: "My projects."}, func(c *lux.Ctx, p struct{}) (any, error) {
	var projects []*Project
	err := c.DB().NewSelect().Model(&projects).Where("owner_ref = ?", c.UserRef()).Scan(c.Context())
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
The user model needs ``SessionVersion int `bun:"session_version" lux:"readonly"` ``: sessions carry it, and `c.LogoutAll()` bumps it to log the user out on every device.
The session user is loaded through the cache, so a logged-in request normally runs no user query; updating or deleting the user drops that entry in every process.
`auth/me`, `auth/logout` and `auth/logout_all` are built in.
Outside production, requests from localhost may send `Authorization: Bearer <email or ref>`, or open any page with `?uref=<email or ref>`, to act as that user.

## Routes

`app.Get`, `app.Post` and `app.Handle` take Go `ServeMux` patterns and a `func(c *lux.Ctx) error`.
Returning a `*lux.Error` (`lux.NotFound`, `lux.Forbidden`, ...) answers with its status and message.
`c.Subdomain()` is the request host in front of the `host` hostname (`acme` on `acme.lvh.me:3000`, `""` on the root host); branch on it instead of ServeMux host patterns, since a host pattern beats lux's own `/authcog` and `/api/` routes on that host.

## Errors

Route errors, `app.Before` errors, panics (routes and API actions alike) and unknown pages all go through one handler:

| | development | production |
| --- | --- | --- |
| `*lux.Error` (4xx) | its status and message | same |
| any other error or panic | 500 with the real message | 500 `internal error` |

* `/api/` answers with the JSON envelope; a 500 adds `error.id`.
* Browsers (`Accept: text/html`) get an HTML page.
  In development a 500 page shows the message, where it broke (the source lines around the panicking app frame, or the failing template file), the stack, the request with `Cookie` and `Authorization` masked, and `c.Var`.
  Production shows a slim page with the error id.
* Everything else gets plain text, e.g. `internal error (error id 46ee6bca)`.
* If the handler already started writing, the answer is left as is.

Every 500 is logged with `slog` and appended to `exceptions_log` as one JSON line in the [dboss](https://github.com/dux/dboss) exceptions format (`uid`, `dump`, `message`, `user`, `ip`, `method`, `url`, `headers`, `description`, `tags`, `ts`).
The error id is the first 8 characters of `uid`, the fingerprint dboss groups by: a panic's first app frame and panic type, or a returned error's route and message with numbers and quoted values masked.
`url` and `Referer` have credential-like query params masked, and only a fixed set of headers is kept.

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
	return c.Render("main/about") // views/main/about.haml inside views/layouts/main.html
})
```

`c.Render("<layout>/<path>")` answers 200 with `views/<layout>/<path>.{html,haml,md}` inside the layout `views/layouts/<layout>.{html,haml}`.
Names have no extension; two files for one name (`about.html` and `about.md`) are an error.
Templates are `html/template` with `c` as their data; the layout also gets the rendered page as `{{.Content}}`.

```html
<title>{{.Var.title}} - {{.Var.app_name}}</title>
{{with .Var.current_user}}{{.Name}} {{.Email}}{{else}}<a href="/authcog">Sign in</a>{{end}}
<main>{{.Content}}</main>
```

`.md` pages run the template first, then markdown (GFM, safe mode: raw HTML is dropped, so use `.haml` or `.html` for pages that need it).
`.haml` is a small subset compiled to `html/template` source:

```haml
%h1= .Var.title
%a.button#back{href: "/l/{{.Ref}}", hidden: false} Back
%input(type="checkbox" checked)
- with .Var.current_user
  %p= .Email
- else
  %p Not signed in. <a href="/authcog">Sign in</a>
-# a comment, nested lines too
\- a line starting with a dash
```

Supported: `!!!`, `%tag.class#id`, `{ruby: "attrs", flag: true}` or `(html="attrs" flag)`, `= expr`, `- if`/`- else if`/`- else`/`- with`/`- range` (with `{{end}}` added by indentation), `-#` and `\`; any other line is template text.
Filters, multiline, `&=`/`!=` and whitespace markers are not.
Output has no whitespace between lines; a line after text (not a tag) gets one space, so two text lines stay two words.

Development re-reads views on every render; production parses each one once.
Rendering goes into a buffer first, so a template error is a clean 500, never half a page.

## Example

```sh
make example
```

It creates the `lux_go_example` database on your local Postgres unless it exists, then starts the app (`cd example && go run .`; set `PORT` to move it off 3000).
In development the app migrates and seeds on start: the dev user with a "Getting started" list and a "Groceries" list shared with Ana Friend (`ana@example.com`), once.
Open http://lvh.me:3000 and sign in with AuthCog (`auth.authcog.com` accepts `lvh.me` with no setup), or use "Continue as Dev User".
In development the header has a Debug toggle: every user, list and todo then gets a `{ }` button that shows its small and full export and the cache stats.

The UI is [Fez](https://github.com/dux/fez) components loaded from GitHub Pages (`https://dux.github.io/fez/dist/fez.min.js`), no build step: `public/index.html` loads `public/app.css` (theme), `public/app.js` (API and time helpers) and `public/fez/*.fez` (`todo-app`, `todo-lists`, `todo-list`, `todo-form`, `list-form`, `app-dialog`, `debug-drawer`, `app-toast`).
`index.html` and the server pages' layout (`views/layouts/main.html`) both wrap their content in `<div id="main" class="pjax">` and load the same `app.css`, Fez and `app.js`, so links between them swap that container through `Fez.pjax` instead of reloading.
A swap keeps the first page's `<head>`, which is why the heads must match; links that leave the app (`/api`, AuthCog sign-in, dev login) carry `class="direct"` to load normally.
`app-dialog` is a generic modal: `await Dialog.open(name, props, { title })` mounts any component inside it, which ends it with `Dialog.close(value)` or `Dialog.fail(error)`; Escape and the backdrop resolve `null`.
Clicking a todo opens `todo-form` in it (title, due date, done, delete); clicking the list name opens `list-form` (rename, and delete for the owner).
Exports send times as Unix seconds; the UI converts them with `fromUnix` and sends `updated_at` back as RFC 3339, which the generated `update` compares to the second.
Check the components with `fez compile 'example/public/fez/*.fez'`.

Where each feature is used:

| Feature | In the example |
| --- | --- |
| App config keys | `AppConfig.Todo.MaxPerList` (`todo.max_per_list`), production overrides in `config/config.yaml` |
| Bun models, tags, nullable fields | `User`, `List`, `Todo`; `due_at *time.Time`, `member_refs []string` (`bun:",array"`) with a GIN index |
| Bun queries | `List.Scope` (`? = ANY(member_refs)`), `Todo.Validate` (`Count`), `list/clear_done`, `list/delete`, the text export, the seed (`Exists`) |
| Policies, `Authorize` | `Can` on each model; `Todo.Can` defers to the list |
| `Validator` | `Todo.Validate` caps todos per list |
| `Only`, `Scope` | `user` keeps show/update; `list/list` from `List.Scope` |
| AuthCog, `UseUsers`, `CurrentUser` | `signIn` creates or refreshes the user; `app/info`, `/l/{ref}` |
| `LogoutAll`, `Logout` | "Log out everywhere"; `POST /logout` |
| `Tx` | `list/clear_done`, `list/delete`, the seed |
| Bulk Bun update, `Invalidate`, `ExportList` | `list/check_all` (`NewUpdate` ... `Returning("ref")`) |
| `Export`, `Load` | list owner and members, todo creator (`people`), `debug/export` |
| `Cached`, `Invalidator`, `KeyOf` | `List.Export` caches its todo rows; `Todo.Invalidates` drops them |
| Conflicts | the UI sends `updated_at` on every toggle, todo edit and rename |
| Nullable update | `todo-form` sends `due_at: null` to remove a due date |
| Routes, `Param`, `Text`, `JSON`, `Redirect` | `/l/{ref}`, `/lists/{ref}/text`, `/debug/cache`, `/logout` |
| `c.Var`, `app.Before`, `c.Render` | `/about` (`views/main/about.haml` in `views/layouts/main.html`), `app/info` reads `app_name` |
| `AsSystem`, `AsUser`, `NewCtx` | `seed` |
| Static files, docs | `public/` (Fez UI); `/api` (off in production) |

## Development

```sh
make testdb  # createdb lux_go_test
make test
make vet
```

Tests run against local Postgres (`LUX_TEST_DB`, default `postgres:///lux_go_test?host=/tmp`), each in its own schema.
