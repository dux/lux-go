# lux-go - Go web framework: AuthCog, Postgres models, JSON API

Package `lux` (`github.com/dux/lux-go/lux`) gives a Go app AuthCog sign-in, Postgres models with auto-migrate on [Bun](https://bun.uptrace.dev), per-model policies, cached exporters and a POST-only JSON API with generated CRUD and docs.
Any client that speaks the JSON API works; lux is server only and ships no browser code.
A complete app, shared todo lists with a Fez UI, is in `./example` (see [Example](#example)).

| Path | What |
| --- | --- |
| `lux/` | the library (`import "github.com/dux/lux-go/lux"`) |
| `lux/cache/` | the byte-bounded LRU cache behind every export, and `TTL` |
| `lux/cdn/`, `lux/crypt/`, `lux/fetch/`, `lux/img/`, `lux/jwks/`, `lux/link/`, `lux/locale/`, `lux/ptr/`, `lux/random/`, `lux/text/` | app helpers (see [Helpers](#helpers)) |
| `lux/luxtest/` | the test harness of an app (see [Testing an app](#testing-an-app)) |
| `example/` | the todo app: Go code in `app/code`, `main.go` only calls `code.Main` |

## Quick start

```go
import "github.com/dux/lux-go/lux"

type AppConfig struct {
	lux.Config `yaml:",inline"`
}

var cfg AppConfig

func main() { lux.Main(boot) } // bin/app serve|migrate|seed|help

func boot() (*lux.App, error) {
	app, err := lux.New(&cfg) // reads ./config/config.yaml, connects to Postgres
	if err != nil {
		return nil, err
	}
	lux.Register[User](app, "user")
	lux.Register[Project](app, "project")
	lux.UseUsers[User](app, findOrCreateUser)
	return app, nil
}
```

`lux.New` reads the file itself.
An app that loads its config first, to apply its own environment overrides, calls `lux.LoadConfig(&cfg, "config/config.yaml")` and then `lux.NewWithConfig(&cfg.Config)`.

## Commands

`lux.Main(boot, cmds...)` is an app's `main`: it runs the command named by the first argument (`help` when there is none) on the app `boot` builds, and exits 1 on an error.
It loads `.env` first (`lux.LoadDotEnv`) and refuses to run without `LUX_ENV`, so a server whose `.env` lost it never starts in development.

| Command | What |
| --- | --- |
| `serve` | `app.Run()`, which loads views and locales (production), migrates when `db.migrate`, runs the `OnServe` steps, starts the [job](#jobs) runner, serves, and shuts down gracefully on SIGINT/SIGTERM |
| `migrate` | `app.Migrate(ctx)`: the lux tables, the dated [Migrations](#migrations), the model schema, then the `OnMigrate` steps |
| `seed` | migrates, then `app.Seed(ctx)`: the `OnSeed` steps, refused in production |
| `lux` | the [lux tools](#lux-tools), each a subcommand: `bin/app lux render /x` |
| `help` | lists every command as it is run, groups with their subcommands indented, options included, then the [scripts](#scripts); a bare `bin/app` does the same |

### Lux tools

`bin/app lux <tool>` runs one (`lux/cmd_lux_<tool>.go`); `bin/app lux` lists them.
The name `lux` is reserved, so an app may have its own `render` or `db`.

| Tool | What |
| --- | --- |
| `render [METHOD] PATH [JSON body] [--as EMAIL] [--info] [--write]` | runs one request through the whole app, as from loopback, and prints the body (a JSON reply indented), or with `--info` its status, time and headers; a status of 400 or more fails |
| `routes [--filter TEXT]` | every route in registration order with the file and line that registered it (`lux` for lux's own, its group for a group route), then the API actions; an app's registration helper calls `lux.RouteHelper()` first, as a test helper calls `t.Helper()`, so the line shown is its caller's |
| `api [ACTION] [JSON params] [--as EMAIL] [--write]` | calls an action through `CallAPI`, with every check of `POST /api/<action>`, and prints its JSON reply; without `ACTION` lists the actions with their params (`*` required) |
| `db [--sql QUERY] [psql args]` | `psql` on `db.url` (the pgx `pool_` parameters dropped) |
| `config [KEY]` | the app's whole config struct as loaded for `LUX_ENV`, env overrides applied, every secret, password, token and key and URL password masked; `KEY` picks a part (`db`, `db.url`) |
| `profile ...` | profiles one request, development only, see [Profile](#profile) |
| `jobs` | lists the [jobs](#jobs) with their schedule, status, last and next run and response |
| `job <name> [json opts]` | runs a job now, in the foreground and outside the queue, and prints its log lines; exits 1 when it fails |

`--as` signs the request in as a user by email or ref, in any environment: the command hands the user to the request in process, so it is no way in from the network, and `c.Impersonated()` is true.
In production `render` refuses a method other than GET or HEAD, and `api` any action, without `--write`.

An app adds its own as `lux.Command`, one per file, `app/code/cmd_<name>.go`, passed to `lux.Main`:

```go
// app/code/cmd_sync.go
func syncCommand() lux.Command {
	return lux.Command{Name: "sync", Summary: "pulls the readings once", Args: "[station]",
		Opts: []lux.Opt{
			{Name: "since", Value: "DATE", Default: "today", Summary: "first day to pull"},
			{Name: "dry", Summary: "writes nothing"},
		},
		Run: func(ctx context.Context, app *lux.App, a lux.Args) error {
			return pull(ctx, app, a.Arg(0), a.String("since"), a.Bool("dry"))
		}}
}
```

* `Opts` are `--name value` or `--name=value` options (`Value` is the placeholder help shows) and `--name` flags (no `Value`); they may come anywhere after the command, and after `--` every argument is positional.
  `a.String` gives a value or its `Default`, `a.Bool` a flag, `a.Pos` and `a.Arg(i)` the positional arguments.
  A `Required` value option (no `Default`) must be given: help shows it without brackets, and the command fails with its usage line without it.
* A group has `Sub` instead of `Run`: `bin/app rule lint 12` runs its `lint` subcommand, `bin/app rule` lists the subcommands. Subcommands nest.
* `Args` declares the positional arguments, and lux checks their count: `<id>` or a bare word (`PATH`) is required, `[id]` optional, a trailing `...` repeats the last one (`<file>...`, `[args...]`).
* Lux parses and checks the arguments before the app boots: an unknown option, an option given twice, a flag given a value, a missing value or required option, too few or too many positional arguments fail with the usage line.
  `bin/app <command> --help` (or `-h`, or `bin/app help <command>`) prints the usage, summary and options without a database.
* A wrong invocation, and a `Run` returning `a.Usage()`, prints the error and the usage line and exits 2; any other error prints `error: ...` and exits 1.
* `bin/app help` keeps to one line per command: its positional arguments, its required options and `[options]` for the others.
* `Run` gets a context that ends on SIGINT/SIGTERM.
  A name may be defined once (built-ins and scripts included), so an app cannot replace one.
* In a test, `lux.RunCommand(ctx, app, syncCommand(), "north", "--dry")` parses and runs a command (a group walks to its subcommand) as `bin/app` does once booted; `lux.ParseArgs(cmd, args...)` only parses, for a `Run` written to take an `io.Writer`.

Add the steps where the app registers its models, so a test app built the same way gets them too:

```go
app.OnMigrate(createSystemUser) // after the schema, on every migrate: idempotent rows and data fixes
app.OnSeed(seedDemo)            // development demo data
app.OnServe(startSyncLoop)      // after migrating, before listening; ctx ends at shutdown
```

### Scripts

Every lux app has one entry point, the committed script `./bin/app`, the same in development and on the server: every task is `bin/app <command>`, and `bin/app help` lists them all.
A task that runs before or outside the app is a script in `./bin/app.d`: the build and the tests, and the operator tasks too (`release` packs what `dboss deploy sync` ships, `deploy`, `prod-backup`, `prod-restore`, `prod-fetch`).
A script has a one-line `# description` as its second line and optional `# usage: bin/app <name> ...` lines below: `bin/app build` runs `bin/app.d/build`.
`bin/app` runs the script itself, before Go starts, so the build works before the binary exists; `bin/app help` lists the scripts after the commands.
`bin/app <script> --help` (or `-h`) prints the description and usage lines and never runs the script.
A script and a command may not share a name.
Files the app calls but people do not run stay in `./bin`, outside `bin/app.d`: a bun helper, the asset watcher or dev server dboss starts, the settings several scripts source (`bin/prod.sh`: the box, its database and backups).
A script runs from the app root, `cd "$(dirname "$0")/../.."` when started directly, and checks its own arguments (exit 2 with its usage line on a wrong call).

The build goes to `./bin/compiled/app` (git-ignored).
Every app commits the same `bin/app`, byte for byte: copy it from here, never edit it in an app.
It runs the built binary in production (`LUX_ENV=production`, which dboss sets) and in a release shipped without `go.mod`, so it serves both a box that builds from a git checkout and one that gets a packed release.
In a checkout it defaults to development, drops an exported `DB_URL` (another app's would override `config/config.yaml`), and builds the app to `./tmp/bin/app` before it runs it, not `go run`, which exits 1 for any failure and prints its own `exit status`:

```sh
#!/bin/sh
# the entry point: bin/app <command> runs bin/app.d/<command> or the app's command (bin/app help lists both)
cd "$(dirname "$0")/.."
case "$1" in
*/* | .*) ;;
?*) if [ -f "bin/app.d/$1" ]; then
	cmd=$1
	shift
	case "$1" in
	-h | --help) exec sed -n -e '2s/^# *//p' -e '3,20s/^# *[Uu]sage: */usage: /p' "bin/app.d/$cmd" ;;
	esac
	exec "bin/app.d/$cmd" "$@"
fi ;;
esac
# the binary bin/app build made: in production, and in a release (no go.mod)
if [ "$LUX_ENV" = production ] || [ ! -f go.mod ]; then
	exec ./bin/compiled/app "$@"
fi
# a checkout: development by default, built to tmp/bin/app (not go run, which turns every exit code into 1)
unset DB_URL # one exported for another app would override config/config.yaml
export LUX_ENV="${LUX_ENV:-development}"
mkdir -p tmp/bin
go build -o "tmp/bin/app.$$" . || exit
mv -f "tmp/bin/app.$$" tmp/bin/app # a rename: a running copy keeps its file
exec tmp/bin/app "$@"
```

An app has no Makefile, Hammerfile or other task runner, and no other entry point; `package.json` scripts are the asset build `bin/app.d/build` calls.

## Config

`./config/config.yaml` has a `default:` section, deep-merged with the section named by `LUX_ENV` (`development` by default, or `production`, `test`).
Maps merge per key, other values replace, and an explicit `~` clears a key.
Unknown keys fail with the file line and a spelling hint.
Env `HOST` (the public base URL, e.g. a dev proxy's port), `PORT` (listens on `127.0.0.1:$PORT`), `SECRET` and `DB_URL` override the file.
`lux.LoadDotEnv()` (call it before `LoadConfig`) sets the `KEY=value` lines of `./.env` and `./.env.local` that the environment does not set; the real environment wins over `.env.local`, which wins over `.env`.
`lux.ReadDotEnv()` returns those values without touching the environment.

| key | default |
| --- | --- |
| `host` | required, public base URL |
| `secret` | required, at least 32 bytes |
| `listen` | `127.0.0.1:3000`; the app runs behind a reverse proxy (see `c.IP()` in [Context](#context-and-server-pages)) |
| `static` | off; a dir to serve at `GET /` |
| `views` | `views`; the dir `c.Render` reads |
| `exceptions_log` | `log/app.exceptions.log`; `~` = off |
| `db.url` | required |
| `db.migrate` | `true` |
| `db.max_conns` | `10` |
| `db.statement_timeout` | `30s`; `0` = none |
| `cache.max_mb` | `50`, at least `1`; the row cache, and the `memory` store |
| `cache.ttl` | `1h`; row and export entries |
| `cache.store` | `memory`; the app cache store: `memory`, `dir` or `redis` (see [Cache](#cache)) |
| `cache.dir` | `tmp/app-cache`; the `dir` store's directory |
| `cache.redis` | `redis://localhost:6379/0`; the `redis` store's server |
| `cache.prefix` | required with `redis`: the app's key prefix (e.g. `myapp:`), which `Clear` removes |
| `auth.realm` | `auth.authcog.com`; a host (https) or a base URL such as `http://auth.lvh.me:3000` |
| `auth.path` | `/authcog`; `~` = no sign-in route, for an app that is its own identity provider |
| `auth.hosts` | hostname of `host` and its subdomains |
| `auth.cookie` | `lux_session`, the session cookie |
| `auth.cookie_domain` | off (the request host only); e.g. `lvh.me` shares the session with its subdomains |
| `auth.session_ttl` | `720h` |
| `api.docs` | `true` |
| `locale.default` | `en` (see [Locale](#locale)) |
| `locale.available` | none: no `/<lang>` detection |
| `locale.dir` | `config/locales`: `<topic>/<lang>.txt` or `.yaml` |
| `locale.client` | none: the topics clients may fetch from `/_lux_/locale` (see [Locale](#locale)) |
| `mail.from` | required with `mail.smtp.host` (see [Mail](#mail)) |
| `mail.smtp.host` | off: mail goes to `./tmp/mail` |
| `mail.smtp.port` | `587` |
| `mail.smtp.user`, `mail.smtp.password` | off: no auth |
| `admin_emails` | none: the users `c.Admin()` is true for, the only ones the job viewer admits |
| `jobs.path` | `/lux/jobs`, the job viewer; `~` = none |
| `jobs.subdomain` | off; e.g. `jobs`: the viewer answers only on `jobs.<host>` |
| `jobs.log` | `log/lux_job.log`, the job log; `~` = no file |
| `jobs.queues` | `{default: 1, mail: 4}`: each [job queue](#runner) and how many of its jobs run at once, at least 1; maps merge per key, so `{reports: 2}` adds a queue |

## Models

Models are [Bun](https://bun.uptrace.dev) models: `bun.BaseModel` names the table and `bun` tags name the columns.
Field types are `string`, `int`, `int32`, `int64`, `float64`, `bool`, `time.Time`, `lux.Date` (`date`), `[]string` (`text[]`), `[]float64` (`double precision[]`), `[]lux.Date` (`date[]`), `map[string]any` (`jsonb`, default `{}`) and `[]map[string]any` (`jsonb` holding a list of objects, default `[]`), or a pointer to one.
The Postgres array slices need `,array`; the `jsonb` types refuse it, since a list of objects is one `jsonb` value, never a Postgres array of `jsonb`.
`bun:",type:..."` gives a column its own SQL type with the same Go type and default (``Rate float64 `bun:"rate,type:numeric(12,4)"` ``, ``Code string `bun:"code,type:varchar(3)"` ``), for a schema shaped elsewhere.
A model also embeds `lux.Record` (`ref`, `created_at`, `updated_at`, `creator_ref`, `updater_ref`) and implements `Short`, `Full` and `Can`.
`lux:"required,unique,index,email,readonly,immutable,min=N,max=N"` adds rules, `doc:"..."` documents the API param.
`immutable` is set on create only: `c.Update` and the generated update fail with a field error `can't be changed` when its value differs from the stored row.
lux owns the `Record`: `ref`, `created_at` and `creator_ref` are immutable on every model, only a system context presets `ref` or another user's `creator_ref` on create (else a 403 field error `can't be set`), and the stamps are always lux's.
An optional `CanSet(c, column string) error` (`lux.FieldPolicy`) limits who sets a column, after `Can` allowed the write: `c.Create` asks about each column it sets, `c.Update` about each that differs from the stored row, and a refusal is a 403 field error with its message.
Every column `CanSet` does not refuse is allowed; Record and `readonly` columns are never asked, nor a system context.

```go
func (u *User) CanSet(c *lux.Ctx, column string) error {
	if column == "is_locked" && !isAdmin(c) {
		return errors.New("is for administrators only")
	}
	return nil
}
```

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

`lux.Date` is a calendar date with no time and no zone, for dates people mean as days (an invoice date, a due date), which a `time.Time` would move across midnight in another zone.
It is `"2006-01-02"` in JSON and API params; the zero Date is "no date" (`null` in JSON, `""` from `String`).
Make one with `NewDate`, `ParseDate` or `DateOf(t)` (the day in `t`'s own zone: `DateOf(now.In(zagreb))`); `d.In(loc)` is that day's midnight in `loc`, and `AddDays`, `AddMonths`, `AddYears` (clamped to the month's last day like Ruby's `Date#>>`: Jan 31 plus a month is Feb 28), `Sub` (days), `Before`, `After`, `Compare` and `Format` work on it.

Migrate creates tables, adds missing columns and creates indexes (GIN for arrays and maps).
It never drops columns, renames or changes types (that is a dated [migration](#migrations)); a column the model lacks is logged, and so is an existing column whose type differs from its field's explicit `type:`.
A field that turned into a pointer relaxes its column with `DROP NOT NULL`, and drops the default lux gave it as a non-pointer (`''`, `0`, `false`, ...) so a nil value stores NULL; a default the app set itself stays.
An `Indexes() []lux.Index` method adds composite indexes, named `<table>_<col1>_<col2>_key` when unique, else `_idx`, cut to the 63 bytes Postgres keeps:

```go
func (*Member) Indexes() []lux.Index {
	return []lux.Index{{Columns: []string{"user_ref", "realm_ref"}, Unique: true}}
}
```

A duplicate on a unique index (tag or `Indexes`) is a field error `is already taken`, on the index's last column.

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
Connections run with `TimeZone=UTC`, so `timestamp` columns of an existing database hold UTC too.
`lux.IsNoRows(err)` is true when a single-row scan found nothing, from Bun (`sql.ErrNoRows`) or pgx.
lux adds `lux.Find[T](c, ref)` and `lux.FindBy[T](c, column, value)` (through the cache, with the Read policy), and `c.Create(obj)`, `c.Update(obj)`, `c.Delete(obj)` (refs, timestamps, policies, validation, hooks, cache invalidation in every process).
`c.Create` sets `creator_ref` (unless a system context preset it) and `updater_ref` to `c.UserRef()`; `c.Update` sets `updater_ref` when `c` has a user, so a system job keeps the last one.
`c.Update` needs a loaded object: it only writes when the row's `updated_at` still matches, else it fails with a 409 `conflict`.
A write done with plain Bun (bulk `NewUpdate`, `NewDelete`) skips all that: call `lux.Invalidate[T](app, ref)` for each changed row (it cascades through `T`'s `Invalidates` like a write), or for each object whose `lux.Cached` entries hold those rows.
`lux.Touch[T](c, refs...)` is Ruby's touch: it sets `updated_at` of those rows to now (moving them up a list ordered by it) and drops only their cached rows, in every process once the transaction ends, so an object loaded after it saves without a conflict; their cached exports stay, so touch objects whose exports hold nothing of `updated_at`.
`lux.LoadOne[T](c, ref)` (through `lux.Load`, no policy: the caller checks access), `lux.FindFor[T](c, ref, action)` (the Read policy, then `action`) and the generated show, update and delete also answer 404 for a soft-deleted row: one whose model implements `lux.SoftDeleter` (`Deleted() bool`) and returns true.

Each `c.Create`, `c.Update` and `c.Delete` runs in its own transaction (a savepoint inside `lux.Tx`): the policy, the stored row of an update read `FOR UPDATE`, `CanSet`, then the hooks around the statement.
The hooks are optional model methods, the flow of lux-fw's db plugin; their `c` is bound to that transaction, so `c.Create` or `c.DB()` inside joins it, and an error rolls everything back.

| Hook | Runs | lux-fw |
| --- | --- | --- |
| `Defaults()` | the generated create, before it decodes the params: a sent zero value overrides the default | column defaults |
| `BeforeSave(c, op)` | create and update (`op`), before validation: normalize fields, fill defaults | `before :cu` |
| `Validate(c)` | create and update, after the tag rules | `validate` |
| `AfterSave(c, op)` | create and update, once the row is written | `after :cu` |
| `BeforeDelete(c)` | delete, before the row is removed: an error keeps it | `before :d` |
| `AfterDelete(c)` | delete, once the row is removed | `after :d` |
| `lux.Changed(m, &m.Field)` | inside the save hooks: the field monitor | `on_change :field` |

```go
func (m *Member) BeforeSave(c *lux.Ctx, op lux.Action) error { // op: lux.Create or lux.Update
	m.Email = strings.ToLower(strings.TrimSpace(m.Email)) // normalize before the tag rules
	return nil
}

func (m *Member) AfterSave(c *lux.Ctx, op lux.Action) error {
	if op == lux.Create {
		return c.Create(&EventLog{Kind: "member/create", ObjectRef: m.Ref})
	}
	if old, ok := lux.Changed(m, &m.RoleSid); ok { // old: the stored role_sid
		return c.Create(&EventLog{Kind: "member/role", ObjectRef: m.Ref, Note: old + " -> " + m.RoleSid})
	}
	return nil
}

func (m *Member) BeforeDelete(c *lux.Ctx) error {
	if m.RoleSid == "owner" {
		return lux.Invalid("the owner can't be removed")
	}
	return nil
}

func (m *Member) AfterDelete(c *lux.Ctx) error {
	return c.Create(&EventLog{Kind: "member/delete", ObjectRef: m.Ref})
}
```

`lux.Changed(obj, &obj.Field)` returns the field's stored value and whether this write changes it, in `BeforeSave`, `Validate`, `CanSet` and `AfterSave`, so a hook reacts to a change without reading the row again.
An update compares with the stored row as Postgres stores values (times to the microsecond, an empty slice or map like nil); on create every field with a value is changed and the stored value is the zero value, the rule `CanSet` follows.
Outside a `c.Create` or `c.Update` of that object, and in the delete hooks, nothing is changed; a pointer that is not a column field of `obj` panics.

`lux.Tx(c, func(c *lux.Ctx) error)` runs everything done with the inner `c` in one transaction; a nested `Tx` is a savepoint.
Cache entries of the objects written inside drop when the outer transaction ends, committed or not.

`lux.Reorder[T](c, refs, column)` writes each ref's index in `refs` to `T`'s int `column` (a drag-to-reorder list) in one transaction: every row must pass `FindFor(Update)`, so one the caller may not change refuses the whole order, and rows already in place are not written.

`lux.Page[T](c, limit, cursor, func(q *bun.SelectQuery) *bun.SelectQuery)` returns one page, newest first, and the next cursor; the function adds the filters (`nil` = every row).
`lux.PageRefs[T](c, limit, cursor, filter)` is the same page selecting only the refs and the next cursor: a list answers `lux.ShortsOf[T](c, refs)` from it, so rows and exports come from the caches.

`lux.ScanTable[T](c, page, narrow, order...)` is the numbered-page twin for paged UI tables: page `page` (1-based) of `lux.TablePageSize` (50) rows of `T`'s `Scope`, narrowed by `narrow` (the table's filters, `nil` for none) and in `order`, plus whether more follow.
A table API answers `lux.TablePage{Rows, Page, More}`; the Scope is its access check.

### Migrations

Auto-migrate only adds; a rename, a drop or a new column type is a dated `lux.Migration`:

```go
app.Migrations(migrate.All...)
```

Migrate runs them in name order, each in its own transaction; an error rolls that migration back and stops Migrate.
Names are `YYYYMMDD_what` in lowercase (`20261211_rename_todo_title`); a bad name, a nil `Run` or a name registered twice panics at boot.
Nothing records which migrations ran: every migration runs on every Migrate, so each must be safe to run again.
The helpers below are no-ops once their change is done, so a migration made of them is already safe.
Order of a Migrate: the lux tables (`lux_kv`, `lux_jobs`), the Migrations, auto-migrate of the models, then the `OnMigrate` steps.
Migrations run before auto-migrate so a rename happens before auto-migrate would add the new column as an empty one.
A fresh database has none of the old tables or columns: the helpers do nothing and auto-migrate creates everything in its new shape.
A helper logs (`lux: migration`) only when it changed something, so a quiet run is a no-op run.

| Helper | No-op when |
|---|---|
| `m.RenameColumn(table, from, to)` | the table is missing, or `to` exists and `from` does not; both columns exist, or neither, is an error |
| `m.RenameTable(from, to)` | `from` is missing; both tables exist is an error |
| `m.DropColumn(table, column)` | the table or column is missing |
| `m.DropTable(table)` | the table is missing |
| `m.ChangeType(table, column, typ, using)` | the table or column is missing, or the column already has `typ` (length and precision included); `using` is the `USING` expression, `""` for none |
| `m.Exec(sql, args...)` | never: the SQL runs every time, so write it with `IF EXISTS` or guard it with `HasColumn` |
| `m.HasTable(table)`, `m.HasColumn(table, column)`, `m.ColumnType(table, column)` | queries for your own guards; `ColumnType` is `""` when missing |

`m.Context()` is the Migrate context.
Tables and columns are plain names on the current schema, quoted for you.

An app keeps one file per migration under `./app/code/migrate/`, named by date like the migration, package `migrate`, each appending to `All` in its own `init`:

```go
// app/code/migrate/20261211_rename_todo_title.go
package migrate

import "github.com/dux/lux-go/lux"

// All is every migration; boot passes it to app.Migrations.
var All []lux.Migration

func init() {
	All = append(All, lux.Migration{
		Name: "20261211_rename_todo_title",
		Run: func(m *lux.Migrator) error {
			return m.RenameColumn("todos", "title", "name")
		},
	})
}
```

`var All` lives in one file of the package (for example `all.go`); the example above shows it inline for brevity.

## Shared store

`app.KV()` is a key-value store with expiry shared by every process, on the unlogged table `lux_kv` that Migrate creates: login codes, single-use nonces, throttle counters.
`Get(ctx, key)` and `Take(ctx, key)` return `(value, ok, err)`; `Take` deletes the key in the same statement, so of concurrent callers exactly one gets it.
`Set(ctx, key, value, ttl)` replaces the value and expiry, `Delete(ctx, key)` removes it.
`Incr(ctx, key, ttl)` returns the new count; the ttl starts when the key is created and incrementing keeps it, so it is a fixed window.
`IncrBy(ctx, key, n, ttl)` adds `n` the same way, for totals such as bytes per window; `n` 0 reads the total without changing it.
`IncrUntil(ctx, key, n, ttl)` is `IncrBy` also returning when the window ends, for a "try again in" answer.
Expired keys read as absent, and every 100th write deletes them; expiry follows the app's clock (`app.Now()`, see [Testing an app](#testing-an-app)).
Calls never join `lux.Tx`, and a Postgres crash empties the table.
`app.KV().Throttle(ctx, key, n, limit, window)` adds `n` to the fixed-window counter `throttle:<key>` and, once the total is over `limit`, returns the time left in the window (at least a second), else 0.
`c.Throttle(key, n, limit, window, msg)` is the same in a request, answering `lux.Invalid(msg)` over the limit.

```go
n, err := app.KV().Incr(ctx, "pass:"+email, 15*time.Minute)
if err != nil {
	return err
}
if n > 5 {
	return lux.Forbidden("too many attempts, try again later")
}
```

## Cache

`app.Cache()` is the app's cache: Go values stored as JSON in the store `cache.store` names.
The values are read and written with the generic funcs of `lux/cache` (Go has no generic methods); `Delete` and `Clear` are methods.

```go
// compute on a miss, cache for 10 minutes
n, err := cache.Fetch(ctx, app.Cache(), "stats/users", 10*time.Minute, func() (int, error) {
	return c.DB().NewSelect().Model((*User)(nil)).Count(ctx)
})

// many keys, the missing ones computed in one call: fix an N+1 with one query
names, err := cache.FetchMulti(ctx, app.Cache(), keys, time.Hour, func(missing []string) (map[string]string, error) {
	return loadNames(ctx, missing) // a key left out is neither cached nor returned
})

v, ok, err := cache.Get[Plan](ctx, app.Cache(), "plan/"+ref)
byKey, err := cache.GetMulti[Plan](ctx, app.Cache(), keys) // only the keys found
err = cache.Set(ctx, app.Cache(), "plan/"+ref, plan, time.Hour)
err = cache.SetMulti(ctx, app.Cache(), map[string]Plan{...}, time.Hour)
err = app.Cache().Delete(ctx, "plan/"+ref)
err = app.Cache().Clear(ctx)
```

* A key is a hit when it exists, whatever its value: a cached `nil`, `false`, `0`, `""` or empty slice comes back as such and is never recomputed, so "nothing found" can be cached too (return `nil` from `fn`). An `fn` error is returned and nothing is cached.
* `ttl <= 0` stores without expiry; `Set` replaces a key's value and expiry.
* Every read decodes a fresh value, so callers may change what they get. Cache concrete types that round-trip through JSON: no funcs, channels or unexported fields, and no `any` holding numbers (they come back as `float64`).
* `Get` and `GetMulti` return an error for a stored value that does not decode into the type asked for; `Fetch` and `FetchMulti` treat it as missing and replace it (a type changed by a deploy).
* `Fetch` runs `fn` once for concurrent callers of one key in a process, and they share its result; when the caller whose `fn` ran was cancelled, the others run `fn` themselves. `FetchMulti` calls `fn` once per call with the missing keys, each once, in the order given.
* The cache is an optimisation for `Fetch` and `FetchMulti`: a store error is logged and the value is computed and returned anyway. `Get`, `GetMulti`, `Set`, `SetMulti`, `Delete` and `Clear` return store errors.
* A `Fetch` can store a value computed before a concurrent `Delete` of its key; give entries a ttl, or cache model data with `lux.Cached`, which guards against that.
* Pick the cache by what ends an entry: `cache.Fetch` with a ttl for a value that may be up to that old whatever is written (a stats count for a minute); `lux.Cached` for a value built from models, which drops when they are written.

| `cache.store` | Store | for |
| --- | --- | --- |
| `memory` (default) | `cache.NewMemory(maxBytes)`: an LRU of `cache.max_mb` in the process | the fastest; each process has its own, so a `Delete` reaches only the process that runs it |
| `dir` | `cache.NewDir(dir)`: one file per key under `cache.dir` (named by the key's SHA-256, written to a temp file and renamed into place), expired files removed when read and by an hourly sweep | survives restarts, shared by the processes of one machine |
| `redis` | `cache.NewRedis(url, prefix)`: every key under `cache.prefix`; `Clear` removes only those (SCAN and UNLINK) | shared by every process and machine; the app does not start when the server does not answer |

Every store implements the `cache.Store` interface (`Get`, `GetMulti`, `Set`, `SetMulti`, `Delete`, `Clear` on bytes), whose rules `cachetest.Store(t, newStore)` checks; an app's own store passes the same tests and goes into `cache.New(store)`.
`app.RowCache()` is lux's own in-memory row and export cache (`lux.Cached`, `lux.Load`), invalidated in every process; apps read its `Stats()`.

## Policies

`Can(c, action)` answers `lux.Read`, `lux.Create`, `lux.Update` and `lux.Delete`.
`Find` checks Read, `Create` checks Create, the generated update checks Update before and after assigning params, `Delete` checks Delete.
`CanSet(c, column)` is the per-column rule under `Can`, asked by `c.Create` and `c.Update` (see [Models](#models)).
`Scope(c, q)` is Read for a list: the generated `<name>/list` applies it, and an app's own list queries should too, since queries with `c.DB()` and `lux.Page` check nothing: their conditions scope the list.
`lux.AsSystem(c)` skips policies, for seeds, jobs and the sign-in callback, and `c.System()` tells such a context apart (code applying a Scope by hand keeps every row for it); `app.NewCtx(ctx)` gives a context outside a request.

## Exports

A model has three shapes: the row (the Go struct, which stays on the server), the short export and the full export.
The short is the object as a list item, the full the object on its own (show, create, update): plain Go data that lux encodes as JSON, the same for every viewer.
A model builds them one of two ways.

* `lux.Shaper`: `Short(c) (any, error)` and `Full(c) (any, error)`, built on every call; wrap costly parts in `lux.Cached`.
* `lux.Exporter`: `Export(c) (map[string]any, error)` builds the full export once per object, and lux caches it as the entry `<model>/export` on the object (see `lux.Cached` below: the object's writes drop it, and so do those of every object whose `Invalidates` reaches it).
  `ShortKeys() []string` names the keys of it the short keeps (nil: all of it); the optional `InlineKeys() []string` (`lux.Inliner`) names the inline export, the smallest shape other exports embed (a user's name and avatar), which is the short without it.
  `Export` runs as system on a context that outlives the request, holds nothing that depends on the viewer, and names related objects by ref.

```go
func (t *Task) Export(c *lux.Ctx) (map[string]any, error) {
	return map[string]any{"ref": t.Ref, "name": t.Name, "description": t.Description,
		"board_ref": t.BoardRef, "creator_ref": t.CreatorRef, "user_refs": t.UserRefs}, nil
}
func (*Task) ShortKeys() []string { return []string{"ref", "name", "board_ref", "creator_ref", "user_refs"} }
func (*Task) Embeds() []lux.Embed {
	return []lux.Embed{lux.EmbedOf[User]("creator_ref", "creator"), lux.EmbedOf[User]("user_refs", "users")}
}
```

Call them through `lux.Short(c, obj)`, `lux.Full(c, obj)` and `lux.ShortList(c, items)` (never nil, so an empty slice encodes as `[]`).
`lux.ShortsOf[Task](c, refs)` is the shorts of the objects with those refs, in their order, through the row cache: a list whose query selects only refs gets its rows and exports from the caches, and only the misses from the database; it checks no policy, so the query applies the viewer's `Scope`.

`Embeds() []lux.Embed` (`lux.Embedder`) holds related objects inline: `lux.EmbedOf[User]("user_refs", "users")` replaces the refs under `user_refs` with the inline exports of those users under `users`, and a single ref (`creator_ref`) becomes one object, `null` when it is missing; `lux.EmbedWhere("member_refs", "members", func(u *User) bool { return !u.IsLocked })` keeps only the objects the func accepts.
Embeds are filled on every read, never in the cache, so a renamed user shows at once without dropping what embeds it; a list loads the objects of all its items at once, and a request loads each object once.
Missing and soft-deleted objects are left out, and no policy is checked.
Embed what an item shows of its own (assignees, author); name by ref what a whole list shares (its board), through `Includes`.

The wrappers also record what the object's optional `Includes() []lux.Key` names: the objects a client needs, as shorts, to show this one (a task its board and status, `lux.KeyOf[Board](t.BoardRef)`).
An API answer carries their shorts once each in `include`, by model name and ref (`{"board": {"<ref>": {...}}}`), recursively: what an included object's `Includes` names comes too.
`c.Included()` returns the same map for a page, after its view ran, to hand to its client; missing and soft-deleted objects are left out.
No policy is checked, as with `lux.Load`: an included object is shown through the one that names it.
A Shaper's export that names objects its row does not records them with `c.Include(lux.KeyOf[User](ref), ...)`; an Exporter embeds them instead, since a cache hit would skip the call.

`lux.Load[User](c, refs)` returns the objects with those refs, keyed by ref, through the row cache: cached rows are reused and the misses load in one query.
It checks no policy, so use it for objects the caller already sees through the object that nests them (a list's owner and members).

`lux.Cached(c, name, deps, func(ctx) (V, error))` caches a value built from models, as JSON, until a write makes it stale.
`name` is unique per use (`"list/todos"`), `deps` the objects the value is built from: one entry per name and deps, so a value per user puts the user in `deps`, and one object can hold several entries.

```go
members, err := lux.Cached(c, "space/members", []lux.Model{space}, buildMembers)
widget, err := lux.Cached(c, "space/widget", []lux.Model{space, user}, buildWidget) // per user
```

An entry drops when a dep is updated or deleted, and when a model whose `Invalidates() []lux.Key` names a dep is created, updated or deleted (`lux.KeyOf[List](t.ListRef)`): a todo drops its list's entries, both lists' when it moves.
The drop cascades: an object named in `Invalidates` whose own model has `Invalidates` drops what that names, so each model names only its direct parents (a comment its task, the task its board, the board its space), and a comment drops the space's entries.
Writes send `pg_notify('lux_cache', ...)`; every running process drops those entries from its in-memory cache.
A value built from a dep read before a concurrent write is returned but never cached, so the cache cannot go back to old data; inside `lux.Tx` nothing is cached.

The build's queries run on the `ctx` it gets.
Outside production lux checks the model rows they read (scanned through Bun, or from the row cache by `Load` and `Find`): each must be a dep, or a row whose `Invalidates` chain reaches a dep.
Any other row is data a write would not refresh: in test `Cached` returns an error naming it, in development it logs a warning once per name.
Add the object to `deps`, have its model's `Invalidates` name a dep, or cache only refs and load the rows with `lux.Load` outside the build (the row cache keeps them fresh).
Queries that scan no model (`Table(...).Column(...)` into plain values) are not checked; a model scanned with some columns (`Column(...)`) must include those its `Invalidates` reads.

## API

Every model gets `<name>/show`, `create`, `update` and `delete`, all for logged-in users.
With `show` comes `<name>/shorts` (`refs`, at most 100): the shorts of those objects, in the order asked, with their `include`; refs that are missing, soft-deleted, refused by `Can(Read)` or repeated are left out, so a client fetches what its store misses and treats an absent ref as gone.
A model with a `Scope(c, q *bun.SelectQuery) *bun.SelectQuery` method also gets `<name>/list` (`limit`, `cursor`), restricted to the rows the scope selects.
`lux.Register[User](app, "user", lux.Only("show", "update"))` keeps only the named actions.
The generated `create` and `update` take every column but the Record and `readonly` ones, and save through `c.Create` and `c.Update`, so `immutable` and `CanSet` apply: a column the caller may not set fails with a 403 field error.
The generated `update` takes an optional `updated_at`: the version the client edited, compared to the second and refused with `conflict` when the object changed since.
In `update`, `null` on a pointer field clears it (`"due_at": null`); everywhere else `null` counts as absent.
Custom actions take a params struct; its field types are the model's (`[]float64` is `number[]`, `lux.Date` is `date`, `[]lux.Date` is `date[]`, `map[string]any` is `object`, `[]map[string]any` is `object[]`), and a `json.RawMessage` field takes any JSON value for the action to decode:

```go
lux.API(app, lux.Spec{Name: "project/mine", Summary: "My projects."}, func(c *lux.Ctx, p struct{}) (any, error) {
	var projects []*Project
	err := c.DB().NewSelect().Model(&projects).Where("owner_ref = ?", c.UserRef()).Scan(c.Context())
	if err != nil {
		return nil, err
	}
	return lux.ShortList(c, projects)
})
```

Calls are `POST /api/<group>/<action>` with `Content-Type: application/json` and one JSON object as the body; a call without params may send an empty body without a Content-Type.
Answers are `{"ok":true,"data":...,"include":{...}}` (`include` only when the exports named objects, see [Exports](#exports)) or `{"ok":false,"error":{"code","message","fields"}}`.
`GET /api` is the guide (HTML in a browser, `?format=md` for markdown) and `GET /api/openapi.json` the OpenAPI 3.1 document.

`app.APIBefore(func(c *lux.Ctx, name string, p lux.APIParams) error)` runs before every action, custom and generated, once its params passed the action's checks: `name` is `group/action` and `p` the body by param name (`p.String("project_ref")` reads a string param).
An error refuses the call, so a rule about a param many actions share (may this user use the project it names?) lives in one place and the actions only narrow by it.

```go
app.APIBefore(func(c *lux.Ctx, name string, p lux.APIParams) error {
	if ref := p.String("project_ref"); ref != "" && !memberOf(c, ref) {
		return lux.Forbidden("not your project")
	}
	return nil
})
```

Pages read through the same actions: the built-in `{{api $ "group/action" "key" value ...}}` runs an action for the page's user and returns its result as Go data, so a template reads the Go fields (`.Name`), not the JSON keys.
The params are key, value pairs and go through every check of `POST /api/group/action`: the login (unless `Public`), the param types, unknown and required params, and the `APIBefore` hooks.
A refusal fails the page with its status (401, 403, 404, 400), and an unknown action or odd pairs fail it with a 500.
The same call (name and params, in any order) again in one request returns the first result without running the action.
The route then only picks the view, and a client that needs the data live calls the same action.
`app.CallAPI(c, "group/action", params)` is the same call from Go, for seeds and tests that drive an app through its actions: `params` is anything that encodes to a JSON object (a map or a struct, nil for none), every check runs for `c`'s user, the result is the action's Go value, and nothing is cached, so a write runs each time.

```haml
- with api $ "project/show" "ref" (.Param "ref")
  %h1= .Name
```

## Auth

`GET /authcog` (`auth.path`) sends the browser to AuthCog and finishes the sign-in when it comes back; `redirect_to` picks the page to land on.
`lux.RealmURL(cfg.Auth.Realm, path, query)` is path on that AuthCog (a bare host is https, a base URL keeps its scheme and port).
The pending sign-ins live in the session, so a sign-in finishes only in the browser that started it.
The `fromProfile` func given to `UseUsers` finds or creates the user, `c.Login(user)` puts it in the session, and `lux.CurrentUser[User](c)` returns it on later requests.
The user model needs ``SessionVersion int `bun:"session_version" lux:"readonly"` ``: the session carries it, and `c.LogoutAll()` bumps it to log the user out on every device.
`c.Logout()` clears the whole session, as does a request whose user is gone or was logged out everywhere.
`c.SetUser(user)` makes user the request's user without touching the session, for requests that authenticate themselves (an API key checked in `app.Before`).
A request with an `Authorization: Bearer` header is never logged in from the session cookie: it is a guest until the app checks its token and calls `c.SetUser`. `c.Bearer()` is that header's trimmed token (`ok` false without one).
`c.SessionUserRef()` is the ref the cookie is logged in as, so an app can tell such a request's user from the cookie's (e.g. before trusting session data).
The session user is loaded through the cache, so a logged-in request normally runs no user query; updating or deleting the user drops that entry in every process.
`auth/me`, `auth/logout` and `auth/logout_all` are built in; an app action of the same name, registered with `lux.API`, replaces the built-in one (e.g. a `logout_all` with the app's own rule).
Outside production, requests from localhost (`c.IP()`) may send `Authorization: Bearer <email or ref>`, or open any page with `?uref=<email or ref>`, to act as that user; `c.Impersonated()` is true for such a Bearer request, so the app does not check its token again.
A Bearer value that names no user is left to the app, as in production (an API key it checks itself).
`c.Admin()` is true when the session user's email is one of `admin_emails` (case-insensitive), false for guests: the [job viewer](#viewer) admits only them, and the app's own admin pages may ask the same.

## Sessions and CSRF

`c.Session()` is a JSON map sealed with AES-256-GCM (key from `secret` through HKDF-SHA256) into the one `auth.cookie` cookie, which also holds the login and the CSRF token: `Get(key, &out)`, `GetString(key)`, `Set(key, v)`, `Delete(key)`, `Clear()`.
A tampered, foreign or expired cookie reads as an empty session; of several cookies with the name, the first that unseals is used.
A changed session goes out as `Set-Cookie` right before the response starts, or when the handler ends without writing; set it before writing the body.
The cookie is `Path=/`, `HttpOnly`, `SameSite=Lax`, `Secure` over https, `Max-Age` `auth.session_ttl` (renewed on every change), and `Domain=auth.cookie_domain` when the request host is that domain or one of its subdomains.
Any other host (e.g. a custom domain pointed at the app) gets a host-only cookie, since a browser drops a cookie whose `Domain` does not match.
With `auth.cookie_domain`, every write on a host under it also deletes a host-only cookie of the same name (left from before it was set), so it cannot shadow the session or survive a logout.
The cookie holds about 4 KB, so keep the session small.
On a context from `app.NewCtx` the session lives in memory only.

`c.CSRF()` is the session's token (32 random bytes, base64url), made on first use and rotated by `c.Login`.
A request other than GET, HEAD and OPTIONS that carries the session cookie and no `Authorization: Bearer` header must send it as the `X-CSRF-Token` header or a `_csrf` form field, else it fails with 403 `csrf`.
The field is read only from urlencoded and multipart bodies (so a JSON body stays unread) of at most 32 MiB; send the header with bigger uploads.
Bearer requests need no token because the cookie never logs them in; any other `Authorization` header (such as Basic, which browsers add on their own) does not skip the check.
Pages put it in `<meta name="csrf-token" content="{{.CSRF}}">` for scripts, forms in `<input type="hidden" name="_csrf" value="{{.CSRF}}">`.
`app.CSRFExempt("/saml/acs/")` turns the check off for paths with that prefix, for endpoints other sites post to.

## Streams

Server-sent events push messages from the server to open pages: `GET /_lux_/stream`, registered by lux like `/api/`.
A browser holds one stream, scoped to its session, and the client takes no parameters: the server decides what the stream carries, so a channel name is the audience.

```go
app.SessionChannels(func(c *lux.Ctx) []string {
	if c.UserRef() == "" {
		return nil // a guest gets 403, which EventSource treats as final
	}
	return []string{"user:" + c.UserRef()}
})

app.Publish(ctx, "user:"+ref, map[string]any{"topic": "inbox", "count": 3})
```

`app.SessionChannels(fn)` runs for every connection after the `Before` hooks, so `c.UserRef()`, `c.Session()` and `c.Var` are there; register it before `Run`.
Nil or empty answers 403, and without the call the endpoint answers 501; names that are not valid channels are dropped.
`app.Publish(ctx, channel, data)` takes anything JSON encodes, from a request, a goroutine or a job, and every open stream on that channel in every process on the database receives it.
Delivery goes through `pg_notify('lux_stream', ...)` and the process's `Listen` (which `Run` starts, one LISTEN connection shared with the cache invalidation), so a process that never calls `Listen` publishes but does not receive.
Publish runs outside any `lux.Tx`: call it after the commit it announces.
`app.CloseChannel(ctx, channel)` ends every open stream on that channel in every process; EventSource reconnects and `SessionChannels` decides again, so call it after a logout or a revoked role.
`app.StreamSubscribers(channel)` counts this process's open streams on a channel.

A channel name is `<prefix>:<id>[:<more>]`: parts of ASCII `[a-zA-Z0-9_.-]`, at most 128 characters in all; `lux.ValidChannel(name)` checks it, and `Publish` returns an error for anything else.
The NOTIFY payload limit applies: the encoded message may not exceed `lux.MaxStreamPayload` (7900 bytes), else `Publish` returns an error, so send a pointer and let the client fetch the detail.
Nothing is replayed: a stream receives what is published while it is open, delivery is at most once, and a page refetches its state when the stream reopens or reports `resync`.

A model with `Channels() []string` (`lux.ChangeNotifier`) has its writes announced: after a create, update or delete through lux commits, every channel the new object or the stored row names gets `{"topic": "changed", "keys": ["task/<ref>", "board/<ref>", ...]}`, the object first, then what the write dropped through `Invalidates` (cascading), then what it announces.
`Announces() []lux.Key` (`lux.Announcer`) names objects a write tells clients about without dropping their cache entries: a task names its space, whose pages list the task, though no cached space export holds task data.
The keys come from the new object, the stored row and every object the write drops on its way.
The frames go out with `pg_notify` inside the write's transaction, so a rollback sends nothing; a frame over the payload limit carries the object's key alone.
The keys hold no data: a client refetches what it shows of them through `<name>/shorts`, which checks `Can(Read)`, so a channel per space or board (`space:<ref>`) is narrow enough.
Writes done with plain Bun or SQL (and `lux.Invalidate`) announce nothing.

Every frame is one `data:` line holding `{"channel": ..., "data": ...}` on the default message event; the client routes on `channel`, and on `data.topic` when the payload is an object.
`{"resync": true}` says messages may have been lost: this connection's buffer (256 messages) overflowed and was dropped, or the LISTEN connection was lost and came back.
The handshake sends a random `retry:` of 1 to 5 seconds, so tabs do not all reconnect at once after a deploy, and `: ping` goes out every 30 seconds so proxies keep the connection open.
The stream lifts the server's read deadline and gives each write 30 seconds, so a reader that stopped reading ends its own stream.
On shutdown `Run` ends every open stream before `Shutdown`, so they do not hold it until its timeout.

## Routes

`app.Get`, `app.Post` and `app.Handle` take Go `ServeMux` patterns and a `func(c *lux.Ctx) error`; `app.Match("GET POST", "/", h)` registers one handler for several methods, and every other method answers 405 with an `Allow` header.
Returning a `*lux.Error` (`lux.NotFound`, `lux.Forbidden`, ...) answers with its status and message.
`c.Subdomain()` is the request host in front of the `host` hostname (`acme` on `acme.lvh.me:3000`, `""` on the root host or a host outside it); route by host with groups instead of ServeMux host patterns, since a host pattern beats lux's own `/authcog` and `/api/` routes on that host.

An app serving several sites from one process gives each a route group, a `ServeMux` of its own for the hosts it claims:

```go
promo := app.Group("promo").Subdomain("", "www") // "" = the host itself, never an outside host
promo.Get("/{$}", home)
dash := app.Group("dash").Subdomain("app").Before(requireLogin)
dash.Get("/projects/{ref}", project)
tenant := app.Group("tenant").Subdomain("*").Default().Before(loadTenant)
tenant.Handle("/", tenantPage)
```

A group registers its routes like the app does: `Get`, `Post`, `Match` and `Handle`.
`Subdomain("*")` claims any other subdomain at any depth, `Default()` every host no group claims (custom domains, unclaimed subdomains); an exact name beats `*`, which beats `Default`, and a host claimed twice panics at registration.
lux matches the group once per request, before the `app.Before` hooks, so they can read its name from `c.Group()` (`""` when no group claims the host); a context lux did not serve, such as a test's with `R` set, matches its host on the call.
A request then goes to the app routes when one matches (`app.Handle`, lux's `/api/` and auth paths), else to its group: the group's `Before` hooks run first (a hook that answers ends routing), then its route, or its 404 or 405, so a path registered on one site never answers on another.
App routes never run group hooks, so a tenant lookup in `Before` stays off `/api/` and the other app-wide paths.
`Isolated()` keeps the app routes off a group's hosts altogether: `app.Handle` routes, lux's `/api/`, auth, stream, locale and job viewer paths and `/healthcheck` are the group's own paths there (its routes, else its 404, as a page, not the API envelope), so a host serving outside content owns every path (a tenant's site, a custom domain: `app.Group("site").Subdomain("*").Default().Isolated()`).
The `app.Before` hooks still run, and so does the session, so a signed-in user is known on such a host when the cookie reaches it.
Groups and `static` exclude each other: its `/` catch-all would hide every group.

`GET /healthcheck` answers `ok` before the session, the user and `app.Before`, and is not logged.
The server allows 10s for the request headers, 30s for the whole request with its body, 60s from the headers to the end of the answer and keeps idle connections 120s; a handler that needs longer, such as a slow upload, extends its own deadlines with `rc := http.NewResponseController(c.W)`, `rc.SetReadDeadline(...)` and `rc.SetWriteDeadline(...)`.
`c.JSON(status, v)` writes `lux.MarshalJSON(v)`, the API envelope's encoding: `json.Marshal` without HTML escaping (`<`, `>` and `&` stay as they are).
`c.OK(data)` answers 200 with the API's success envelope `{"ok":true,"data":...}` (with `include` as in the API), for a plain route that speaks the API's format (a multipart upload, a webhook); its errors already get the failure envelope under `/api/`.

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
`url` and `Referer` have credential-like query params masked (names containing `pass`, `token`, `secret`, `key`, `auth`, `sso`, `otp`, `card`, `cvv`, `code`, `state` or `callback`), and only a fixed set of headers is kept.
`app.SecretParams("user", ...)` masks more param names (exact, case-insensitive).

## Context and server pages

Every handler, action, policy and validator gets the request as `c *lux.Ctx`.
`c.Var` is a per-request `map[string]any` shared by every copy of `c` (`AsSystem`, `AsUser`, `Tx`); lux sets `current_user` (nil for guests) and the app fills the rest.
`app.Before(func(c *lux.Ctx) error)` runs before every request, static files included, once the user is known; an error answers the request, and so does a hook that writes the response itself (`c.Redirect`, a static file): routing is skipped.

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

`c.IP()` and `c.Country()` trust the proxy in front: lux expects a reverse proxy such as dboss on loopback. Both are `""` outside a request (`app.NewCtx`).
When the TCP peer is loopback, `X-Real-IP` is the client, unless that address is in Cloudflare's published ranges (built in), then `CF-Connecting-IP` is, and `CF-IPCountry` gives `c.Country()` (upper-case ISO code, `""` for unknown and Tor).
Any other peer is the client itself and its headers are ignored; `c.Country()` is then `""`.
The exceptions log records `c.IP()`.

`c.Render("<layout>/<path>")` answers 200 with `views/<layout>/<path>.{html,haml,md}` inside the layout `views/layouts/<layout>.{html,haml}`.
`c.RenderIn(layout, name)` renders any view `<dir>/<name>` inside `views/layouts/<layout>`, or alone when `layout` is `""` (dialogs, XHR fragments).
`c.RenderStatus(status, layout, name)` is the same with another status (a login wall's 403, an app's error pages).
`c.RenderString(layout, name)` returns the HTML instead of answering, for mail bodies; it also works on `app.NewCtx(ctx)`.
Names have no extension; two files for one name (`about.html` and `about.md`) are an error.
Templates are `html/template` with `c` as their data; the layout also gets the rendered page as `{{.Content}}`.
`{{partial "shared/card" .Var.item}}` renders `views/shared/card.{html,haml,md}` with that data, and partials may call partials.
`app.Funcs(template.FuncMap{...})`, called before `Run`, adds funcs to every page, layout and partial.
A func that needs the request takes the page data as its first arg (`{{myFunc $}}`): `lux.PageCtx(data, "myFunc")` is its `*lux.Ctx` in a page and a layout alike, else an error naming the func.
The built-in `api` func reads data through an API action (see API); `form` and `field` render forms (see Forms).

```html
<title>{{.Var.title}} - {{.Var.app_name}}</title>
{{with .Var.current_user}}{{.Name}} {{.Email}}{{else}}<a href="/authcog">Sign in</a>{{end}}
<main>{{.Content}}</main>
```

For [Fez](https://github.com/dux/fez) pjax, `c.RenderPage(layout, name)` answers the bare view to an XHR that is not a pjax navigation (dialogs, partial reloads) and to `?layout=false`, else the view in `layout`.
`c.Redirect(url)` answers 302, except to an XHR (`X-Requested-With: XMLHttpRequest`) going to another origin: that gets 409 with the `Location`, since the XHR would follow a 302 into the other origin's CORS refusal, while fez pjax navigates the browser to the `Location` of a non-200 (a sign-in link clicked inside a pjax page).
Every layout around the `.pjax#main` container calls the built-in `{{pjaxLayout $ "main"}}` in its head: the meta tag tells fez which layout is mounted and the `X-Pjax-Layout` header which one a response carries, so a navigation into another layout loads as a full page.

`c.CSPNonce()` is the request's Content-Security-Policy nonce: random, made on first use and the same for the whole request (kept in `c.Var["csp_nonce"]`, so copies of `c` share it).
The app puts it in its policy header as `script-src 'nonce-<value>'`, and every inline script carries it: `<script nonce="{{cspNonce $}}">` in a page, layout or partial given `$`, and the HAML `:javascript` filter adds it by itself.
A policy without `'unsafe-inline'` then runs only the scripts the server rendered for this response.
Fez pjax keeps that on navigation: it runs a response's inline scripts only when they carry the nonce of the response's own policy header, as new `<script>` elements with the page's nonce (`import 'fez/csp'` with the fez bundler plugin also keeps component templates free of eval).

`.md` pages run the template first, then markdown (GFM, safe mode: raw HTML is dropped, so use `.haml` or `.html` for pages that need it).
`.haml` is a small subset compiled to `html/template` source:

```haml
%h1= .Var.title
%a.button#back{href: "/l/{{.Ref}}", hidden: false} Back
%input(type="checkbox" checked)
%ui-icon.hover:text-red{size: 14,
  title: 'it\'s "here"'} gear
- with .Var.current_user
  %p= .Email
- else
  %p Not signed in. <a href="/authcog">Sign in</a>
:javascript
  window.ref = {{.Var.ref}};
-# a comment, nested lines too
\- a line starting with a dash
```

Supported: `!!!`, `%tag.class#id` (`:` allowed, for variants such as `.hover:underline`), `.class` or `#id` alone for a `div`, `{ruby: "attrs", 'quoted-key': 'single', size: 14, flag: true}` or `(html="attrs" single='x' flag)` (both may continue on the next lines until they close), `%tag= expr`, `= expr`, `- if`/`- else if`/`- else`/`- with`/`- range` (with `{{end}}` added by indentation), `- $name := expr` (a template variable until the end of the block it is in), `-#`, `\` and the filters `:javascript` (`<script nonce="{{cspNonce $}}">`), `:css` (`<style>`), `:plain` and `:preserve` (the indented lines as is, newlines kept); any other line is template text.
Ruby code, `#{}` interpolation, `&=`/`!=`, `|` multiline, whitespace markers, nested `data: {}` hashes and other filters are not.
Output has no whitespace between lines; a line after text (not a tag) gets one space, so two text lines stay two words.

Development re-reads views on every render.
Production parses every view under `views` once, when `Run` starts (a view that fails to parse stops the boot), and never reads the dir again, so files replaced under a running process are not mixed in; code outside `Run` (a job, a CLI command) loads them on its first render.
Rendering goes into a buffer first, so a template error is a clean 500, never half a page.

## Forms

One form helper for every app, the markup of lux-fw's `HtmlForm` and `HtmlInput` that lux-fw's Fez inputs read.
Every page, layout and partial has the built-in `form` and `field` funcs; the `api-form` element is written in the view and the helper renders what goes inside:

```haml
- $f := form $ .Var.pay_method "done" "follow"
%api-form{action: "{{$f.Action}}", done: "{{$f.Done}}"}
  = $f.Row "name"
  = $f.Row "kind" "as" "select" "options" .Var.kinds "null" "-- none --"
  = field $ "disposal_date" "as" "date" "label" "Date" "value" (today $)
  = $f.Submit "Save" "delete" "/pay-methods"
  = $f.Hidden
```

`form $ obj [key value ...]` takes the record the form edits (a loaded one: update, a new one: create) or `nil` for an action with no model.
`$f.Action` is `/api/<name>/create` or `/api/<name>/update`, `<name>` being the name the model is registered under (`lux.Register[T](app, name)`), never derived from the type; the `"action"` option replaces it.
`"done"` is api-form's done handler: `refresh` by default, a path, or `"follow"`, the record's page from `FormRecordPath` (`/bills/REF` for a new record, which api-form fills in with the created ref).
`lux.Authorize` asks the model's `Can` for create or update: a record the viewer may not save has `$f.Denied`, and its first row, `Submit`, `Hidden` or `$f.Notice` renders `<ui-info type="error">` with the message (up to ` - `), once.
Go code calls `lux.NewForm(c, obj, kv...)` and `lux.FormField(c, name, kv...)`, the same funcs.

`$f.Row "col" [key value ...]` renders `<div class="form-row as-<as>"><label for="id">Label</label>input hint</div>`.
Label, hint, icon, input kind, options and value come from the model's struct tags and field, each overridden by an option of the same name; options a row does not use are attributes of the input (props of a Fez element):

| tag | meaning |
|---|---|
| `label:"Name"` | label text, else the column humanized (`unit_price` is "Unit price", a `_ref`, `_id` or `_sid` suffix dropped) |
| `hint:"..."` | `<small class="gray">` after the input |
| `as:"date"` | input kind, else a record column guesses: options given is `select`, `bool` is `checkbox`, `lux.Date` is `date`, `time.Time` is `datetime`, anything else `string`; a row without a record is `text` |
| `icon:"search"` | icon of a `string` input |
| `options:"name"` | option set name, see below |
| `default:"x"` | value of a blank column |

Other row options: `"info"` (text under the label), `"flag"` (a `ui-flag` after the label: `true`, a two letter locale or a style), `"null"` (the first, empty option of a select), `"placeholder"` (an `email` column and a column ending in `url` get one by default).
`"collection"` is `"options"`.
A row without a record takes its value from the query parameter of its name.
`id` is `i_<n>`, counted per request; the input's `name` is the column.
`$f.HiddenField "partner_ref" .Ref` is a hidden input (`"type" "number"` for a number); `$f.Hidden` renders what no row sent: a saved record's `ref`, a new record's text columns.
`$f.Submit "Save" [key value ...]` is the button row: `"icon"`, `"class"`, `"style"`, `"cancel"` and `"back"` (links after the button), `"delete" "/list"` (the saved record's inline-confirmed delete button, then going to that path), `"narrow"`, `"after"`; the rest are attributes of the button.
There is no `_csrf` input: api-form sends the token as a header.

Built-in input kinds: `string` and `text` (with `"prefix"` and `"icon"`), `password`, `email`, `range`, `file`, `hidden`, `textarea`, `memo` and `raw` (`input-textarea`), `date` and `datetime` (`input-date`, `input-datetime`, ISO values; a `time.Time` shows in the `FormLocation` zone, UTC by default), `checkbox` (`input-checkbox`), `checkboxes` (one checkbox per option, posted as `name[]`), `select` and `select_dialog` (`input-select`, `input-select-dialog` with `<option>` children; a select of a number column gets `data-type="number"` so api-form posts a number), `dialog` (`input-dialog`, `"class" "<registered model>"` titles it with that record's `DisplayName()` or `Name`) and `cdn_file`, `cdn_image`, `image` (`input-image`).
Fez elements get their options as one JSON object in `data-props`; a float is printed as Ruby's `Float#to_s` (`8.0`).

Options of a select or checkboxes row: `"options"` is a literal list (`[][2]string` value and label pairs, `[]string`, `[][]string`, `map[string]string` ordered by key, or a value with `Select() [][2]string`, `lux.FormSelect`) or a name.
A name is an option set registered with `app.FormOptions`, else asked of the record: a model with `Options(c *lux.Ctx, name string) [][2]string` (`lux.FormOptioner`) answers per record, so its lists may depend on its owner.
Without `"options"` the column name is the name.

Register what is app specific before `Run`; each panics on a bad or duplicate registration:

```go
app.FormTag("currency", "input-currency")             // as "currency": <input-currency data-props=...>
app.FormInput("partner", func(in *lux.FormInput) (string, error) {
	if ref := in.Str("value"); ref != "" {
		in.Set("title", partnerName(in.Ctx, ref))
	}
	return in.Tag("input-partner"), nil
})
app.FormOptions("invoice.payment_methods", func(c *lux.Ctx) [][2]string { return methods })
app.FormRecordPath(func(m lux.Model) string { return pathOf(m) })
app.FormLocation(zagreb)
```

`FormInput` registers an input kind (`"as" "partner"`, or the `as` tag): the func returns the markup inside the row.
It reads the row through `in.Get`, `in.Str`, `in.Has`, `in.Set`, `in.SetDefault`, `in.Take`, `in.Options()` (the resolved option list), `in.Ctx`, `in.Form`, `in.Name` and `in.Record`; `in.Tag(element, drop...)` writes the element with every option but `options` (and `drop`) as `data-props`.
A built-in kind cannot be replaced.
`lux.ModelFields(type)` is the columns of a model struct by bun name with their tags (`lux.ModelField`), for app code that reads the same tags.

## Verbose log

With the verbose log on, every request's `request` line is followed by the views it rendered and the SQL it ran, in order:

```
INFO request method=GET path=/spaces/k3x9 status=200 ms=41
  sql      3.1ms  SELECT "s"."ref", ... FROM "spaces" AS "s" WHERE (ref = 'k3x9')  -- app/code/view_page.go:88
  view     6.0ms  app/views/main/spaces/ref/boards.haml
  view     1.2ms  app/views/shared/board_card.haml x4
  view     2.0ms  app/views/layouts/main.haml
```

A view line is the template file and its render time (its partials included), and repeated renders of one view in a row fold into one line (`x4`).
A SQL line is the query with its values, its time and the app line that ran it (a query lux runs on its own names the lux line); queries over 2000 bytes are cut.
The lines of a request are written in one block after its `request` line, to the `log` package's output, which follows `slog.SetDefault`.
SQL outside a request (a seed, a job) is written as it runs.

It is off in production.
In development and tests env `LUX_DEBUG=1` (e.g. in `.env`) turns it on at start and `app.SetDebug(on)` switches it for the running process; in development the dev menu and `POST /lux/dev/debug?on=1|0` (without `on` it flips) do too, and `GET /lux/dev/debug` answers `{"ok":true,"data":{"on":...}}`.

```sh
curl -X POST 'http://localhost:3000/lux/dev/debug?on=1'
```

## Dev menu

In development (`LUX_ENV=development`, not tests) every page lux renders with a layout (`c.Render`, `c.RenderIn`, `c.RenderStatus`) loads `/lux/dev.js` before `</body>`, with the request id and the CSP nonce.
Cmd/ctrl + right click anywhere opens the menu (a plain right click keeps the browser's; on macOS ctrl + click opens it too); Escape or a click outside closes it.
It is plain JS in a shadow DOM, so it works with any front end and the app's CSS never reaches it; a static page (no layout render) adds `<script src="/lux/dev.js" defer></script>` itself.

* Verbose log: the on/off switch of the [verbose log](#verbose-log).
* Requests: the page's request with its status and time, then up to 3 later HTML responses for other URLs (an open dialog, a fragment). `report` copies the request's profile as Markdown, `cmd` the `bin/app lux profile` line that runs it again as the same user.
  Under each, one templates line (file count and the page's own template), one SQL line (query count, time, shapes and the shapes per label as in [Profile](#profile)) and the cache reads.
  A click on the templates line opens the templates dialog: the views, partials and layout, each file once in render order with its render count (render times are in the [verbose log](#verbose-log) and [Profile](#profile)); a click opens the file in VS Code (`vscode://file/...`), `copy` copies its `./` path, `copy all` every path.
  A click on the SQL line opens the SQL dialog, in run order (every query) or by shape (the most time first, with the app lines that ran it); each formatted, with its time, share of the SQL time, rows, the cache it fills, its labels and, for a query, `same as #N` for an exact repeat. Above them the totals (queries, time, rows, shapes, repeats, slowest, count per statement). A click on an app line opens it, `copy` copies one query, `copy all` every query with its stats as SQL comments.
* Login as: the current user; a click opens the users, recently updated first, searched by email or name (when the user model has a `name` column). A click on one (or Enter for the first) reloads the page with `?uref=<email>` (see Auth), `log out` clears the session.

Every development response carries its request id in `X-Lux-Dev`; the menu reads the page's from its script tag and later ones from the `fetch` and `XMLHttpRequest` responses it watches, so it follows fez pjax navigations.
lux keeps the last 200 requests that rendered a view or ran SQL in memory.
The menu's endpoints answer only loopback requests (a dev proxy such as dboss passes), ahead of the session, the CSRF check and `app.Before` (like `/healthcheck`), so a login wall never blocks them:

| path | answers |
| --- | --- |
| `GET /lux/dev.js` | the menu |
| `GET`, `POST /lux/dev/debug` | the verbose log switch |
| `GET /lux/dev/requests/<id>` | `{root, request: {method, path, status, ms, user, views: [{file, ms, count}], sql, sql_ms, groups, queries, cache}}` (`groups`, `queries` and `cache` as `bin/app lux profile --json`); `root` is the working dir the view and app files are relative to; `?format=text` or `?format=md` answers the profile report instead |
| `GET /lux/dev/users?q=` | up to 20 `{ref, email, name}` |
| `GET /lux/dev/logout?to=<path>` | clears the session and redirects to `to` (a local path, else `/`) |

## Profile

`bin/app lux profile [METHOD] PATH [JSON body] [--as EMAIL] [--explain] [--json]` runs one request inside the app, in development only, and reports the SQL it ran, its cache reads and the views it rendered.
It goes through the whole app like a browser request from loopback (`--as` is the dev Bearer impersonation, `PATH` may be a full URL for another host).
A GET or HEAD runs twice and the report is the second run, on the cache the first one filled: the SQL a warm server sends, with the cold run's totals next to it.
Any other method runs once, since it writes.

```sh
bin/app lux profile /spaces/k3x9 --as ana@example.com --explain
bin/app lux profile POST /api/task/list '{"board_ref":"x"}' --as ana@example.com --json
```

```
GET /  200  3.9ms  as rejotl@gmail.com
sql 17 queries 1.4ms in 8 shapes  (cold run: 32 queries 62.5ms, 15 cache misses)
cache row 23 hit 0 miss, export 2 hit 0 miss

SQL by total time
  n+1            10x     0.4ms  SELECT "user_ref" FROM "permissions" WHERE (parent_model = ? AND parent_ref = ? ...)  -- app/code/model_permission.go:303
                  1x     0.2ms  SELECT "parent_model", "parent_ref" FROM favorites WHERE (creator_ref = ?) ...  -- app/code/view_window.go:57
```

The queries are grouped by shape (every literal value as `?`, lists folded to `(?...)`), the most time first, each with the app line that ran it and these labels:

| label | meaning | fix |
| --- | --- | --- |
| `n+1` | 3 or more runs of the shape from one app line | one query for all of them: `lux.Load`, `cache.FetchMulti` |
| `dup` | the same query, values included, ran more than once | keep the first result for the request |
| `by-ref` | one row by `ref` outside the row cache | `lux.Load`, which reads the row cache (one ref or many) |
| `miss` | every run loads a miss of the row or export cache | on a warm run, a key that keeps missing: its invalidation or ttl |

The cache line counts the reads of the row cache (`row`: `lux.Load` and the session user), the export cache (`export`: `lux.Cached`) and the app cache (`app`: `app.Cache()`), and the report lists the first missed keys of each.
`--explain` runs `EXPLAIN (ANALYZE, BUFFERS)` on the first query of each SELECT shape, in a transaction it rolls back, and adds Postgres' execution time, shown when it is 1ms or more, and the issues it finds: a sequential scan reading 1000 rows or more, a row estimate off by 10 times or more, a plan node run 1000 times or more (an N+1 inside the query), a sort on disk.
`--json` prints the report as JSON, with `queries`: every query in run order as `{sql, ms, rows, at, fill, error, labels}` (`labels` those of its shape).
The dev menu's `report` copies it as Markdown with the full query of every labelled shape, then every query in run order with its time, rows, app line, labels and `same as #N` for an exact repeat.

## Locale

```yaml
locale:
  default: en          # default
  available: [en, hr]  # empty (default) = no detection
  dir: config/locales  # default
```

Translations are grouped by topic, one folder per topic and one file per language: `<dir>/<topic>/<lang>.txt` or `<dir>/<topic>/<lang>.yaml`.
The extension picks the format, and topics (even languages of one topic) may mix them; lux-fw's locale plugin reads the same files:

```
config/locales/
  auth/en.txt   auth/hr.txt
  main/en.yaml  main/hr.yaml
  admin/en.txt  admin/hr.yaml
```

`.txt` is the lux-fw format, one `key value` per line: the key runs to the first space or tab, the rest of the line is the value (a key alone has the value `""`); blank lines and lines starting with `#` are skipped:

```
# realm sign-in
continue_to Continue to %{name}
profile.title Profile
```

`.yaml` is a map of keys; nested maps are flattened to dotted keys, so `main.profile.title` is read from:

```yaml
# comments are fine
profile:
  title: Profile
greet: "%{name} is here"  # quoted: starts with %
terms: |
  Several lines,
  newlines kept.
```

Values are the text as written (`1.0` stays `1.0`, `yes` stays `yes`), an empty value or `null` is `""`.
Quote a value that starts with `%`, `{`, `[`, `*`, `&`, `!`, `@` or a backtick, or contains `: ` or ` #`.
A list, a merge key (`<<`), a key defined twice (`a: {b: x}` next to `a.b: y`) or a file that does not parse is an error with its file and line, and so is a topic with both `<lang>.txt` and `<lang>.yaml`, or a `.txt` key ending in `:` (the old `key: value` form).

`c.T("auth.continue_to", "name", realm.Name)` looks up `continue_to` in the `auth` file of the request's locale, then in the default locale's file (`.txt` and `.yaml` fall back to each other), then takes a `"fallback", "text"` pair, else returns `[auth.continue_to]`; the other pairs fill `%{name}`, in one pass, so a value that itself holds `%{...}` stays as it is.
Templates call `{{.T "auth.title"}}`, which the template escapes like any text.
`{{.TRaw "auth.terms" "name" .Var.name}}` is the rare translation that carries markup: the translation (and the fallback) is trusted as written, the other pairs are escaped; keep markup out of translations otherwise.
Development re-reads a file when it changes and logs a broken one, whose keys then show the `[key]` marker; production reads them all once, with the views, and a broken file stops `Run`.

Code without an `App` (a CLI, another Go app) uses the package directly: `locale.New(dir, "en", reload)` is the catalog, `cat.T("hr", "auth.title", args...)` the same lookup, `cat.Load()` reads and checks every file once (without reload, `T` calls it first).
`cat.Keys("auth", "hr")` is the sorted keys of `auth/hr` alone, without the default language's, for a test that every language ships the same keys.
`cat.Topic("auth", "hr")` is every key `T` finds in `auth` for `hr`: the default language's keys overlaid by `hr`'s own.
Topic and language names are plain: a name with a dot or a slash has no keys.
`locale.Check(dir, langs...)` reads every file and lists each one that does not parse, each topic without a file for one of `langs` or for a language other topics have, and the keys one language of a topic lacks while another has them; an app runs it in its tests as `luxtest.CheckLocales(t, "../../config/locales", "en", "hr")`, the path relative to the test's package and the languages its `locale.available` (see [Testing an app](#testing-an-app)).

Clients translate from the same files: `GET /_lux_/locale/<topic>/<lang>.json`, registered by lux like `/api/` when `locale.client` lists topics, answers `cat.Topic(topic, lang)` as one flat JSON object (`{"profile.title": "Profil", "greet": "%{name} is here"}`) for a listed topic in the default locale or an available one; anything else is 404, so a topic the client does not list (admin texts) is never public.
It carries an `ETag` of its body and `Cache-Control: no-cache`, so a browser keeps it and revalidates with a 304 until the files change; production builds each answer once.
A layout that knows its page needs a topic starts the fetch with the HTML: `<link rel="preload" as="fetch" crossorigin href="/_lux_/locale/todo/{{.Locale}}.json">`.
The client owns its `t()`; the example's `app.js` has one with the server's rules (see [Example](#example)).

A leading `/<lang>` path segment for an available locale is stripped before routing (`/hr/profile` runs the `/profile` route) and remembered in the session key `locale`; without it the session's locale applies, else the default.
`c.Locale()` is the code, `c.LocalePath("hr")` the current path and query under `/hr` for a language switcher.
A job with no request picks the language itself: `lux.WithLocale(c, "hr")` is a copy of `c` that translates and renders in `hr` (a mail in the reader's language).

## Mail

```yaml
mail:
  from: AuthCog <bot@authcog.com>
  smtp: {host: smtp.example.com, port: 587, user: bot, password: secret}
```

`c.Mail(lux.Message{To, Subject, HTML})` is how an app sends mail: it checks the addresses (a bad one is returned) and adds the message as the opts of lux's own [job](#jobs) `lux_mail`, in the queue `mail` (4 at a time by default).
`To` is one address (`Ana <ana@example.com>` or bare) or a comma-separated list, `Cc` an optional list like it; every address of both gets the mail.
It writes through `c.DB()`, so inside `lux.Tx` the mail goes out only if the transaction commits.
A failed send is retried like any job (60 seconds, then 60% longer each time, 7 attempts), goes to `exceptions_log`, and shows in the job viewer and the job log as `lux_mail`.
`app.SendMail(ctx, msg)` sends one mail here and now and waits: over SMTP with STARTTLS when the server offers it and PLAIN auth when `user` is set (never in clear text, except to localhost).
Without `mail.smtp.host` (development) each message is written to `./tmp/mail/<time>-<subject>.html`, the envelope in a comment on top.
In the test env no mail leaves the process: it goes to `app.SentMail()` (see [Testing an app](#testing-an-app)).
`Message.Inline` carries files in the mail for the HTML to show as `src="cid:<CID>"` (`lux.Inline{CID: "logo", Type: "image/png", Data: png}`): a reader that blocks remote images still shows them, and the development file has them as `data:` URLs.
`Message.Attachments` are files the reader downloads (`lux.Attachment{Name: "invoice-1.pdf", Type: "application/pdf", Data: pdf}`): the mail becomes a `multipart/mixed` with the HTML first; the development file lists them in its comment.
Bodies come from `c.RenderString("mailer", "mailer/login")`; links in them need absolute URLs.

## Jobs

A job is a Go func that lux runs in the background, every so often or on demand, after lux-fw's `LuxJob`: one row per job in Postgres, one runner per database, one log file and an admin viewer.
An app keeps all of its jobs in one file, `app/code/jobs.go`, whose `registerJobs(app)` runs where `boot` registers the models:

```go
func registerJobs(app *lux.App) {
	lux.Job(app, "verify_domains", lux.JobOpts{Every: 6 * time.Hour, Timeout: 10 * time.Minute},
		func(c *lux.Ctx, _ struct{}) (string, error) { return "", verifyDomains(c) })

	lux.Job(app, "daily_digest", lux.JobOpts{Cron: "0 4 * * *"},
		func(c *lux.Ctx, _ struct{}) (string, error) { return sendDigests(c) })

	lux.Job(app, "send_report", lux.JobOpts{Queue: "reports", Retries: 3},
		func(c *lux.Ctx, o struct {
			UserRef string `json:"user_ref"`
		}) (string, error) {
			c.Logf("report for %s", o.UserRef)
			return "sent", sendReport(c, o.UserRef)
		})
}
```

| `JobOpts` | |
| --- | --- |
| `Every` | runs again this long after each start; 0 = on demand only |
| `Cron` | a standard 5-field cron line (`0 4 * * 1-5`, or `@daily`): runs at each match, in UTC unless it starts with `CRON_TZ=Europe/Zagreb`; excludes `Every` |
| `Queue` | the queue it runs in, a name in `jobs.queues`; default `default` |
| `Timeout` | ends the run's ctx; default 60 seconds |
| `Retries` | attempts before a failing job is permanently failed; default 7 |

The name matches `^[a-z][a-z0-9_]*$`, does not start with `lux_` (lux's own jobs, such as [`lux_mail`](#mail)) and is registered once; a bad name, a negative option, a bad `Cron`, `Every` with `Cron` or a queue `jobs.queues` lacks panics at registration.
The func gets a system context (`AsSystem`) whose ctx ends on the timeout, so a job returns once `c.Context()` is done: lux can't stop a goroutine that ignores it.
Its opts are the row's JSON decoded into `P`, unknown fields being an error; a job without opts takes `struct{}`.
What it returns is its response, of which the row keeps the first 255 characters.
`c.Logf(format, args...)` writes a line to the [job log](#job-log); outside a job it goes to slog, so helpers shared with requests can call it.

A job's rows live in `lux_jobs`, which Migrate creates: `ref`, `name`, `opts`, `retry_count`, `run_at`, `status_sid` (`s` scheduled, `r` running, `f` failed, `d` done, `x` permanently failed), `response`, `created_at` and `updated_at`.
An app ported from lux-fw keeps LuxJob's own table and its rows: Migrate upgrades it once to this shape (`text` for its varchar columns, `timestamptz` for its timestamps, read as UTC).
`response` is nullable and a null one reads as empty, the way lux-fw writes it, so a lux-fw rollback runs its `db:am` on the same table without changing it.
A recurring job (`Every` or `Cron`) has one row, which the runner creates when it starts: an `Every` job first runs then, a `Cron` job at its next match.
Each time it starts its `run_at` moves ahead, `Every` later or to the next match, so a `Cron` job keeps its times however long a run takes or a deploy lasts; one that was due while no runner ran runs once, then waits for its next match.
A one-off job gets a row each time it is added, deleted once it succeeded.

A job is added by:

* `c.AddJob(name, opts)` (`LuxJob.add`): a one-off job gets a new row, due at once; a recurring job's row takes the opts and is due at once. The opts are checked against the job's, and it writes through `c.DB()`, so inside `lux.Tx` the job is added only if the transaction commits.
* the viewer's Run or Add to queue, which do the same.

`bin/app lux job <name> [json opts]` runs a job here and now in the foreground, outside the queue, without reading or writing a row; `app.RunJob(ctx, name, opts)` does the same from Go and returns the response, e.g. in a test.

### Runner

Every serving process (`bin/app serve`) starts the runner, but only one per database schema works: the one that holds a Postgres advisory lock on a connection of its own.
The others try the lock every 5 seconds and take over when its holder goes, since Postgres frees the lock with the connection.
It runs the due rows oldest `run_at` first, each queue as many at once as `jobs.queues` gives it (`default: 1` and `mail: 4` unless the config says otherwise), each in a goroutine of its own:

* a slow job holds up only its own queue, so give long jobs a queue of their own (`jobs.queues: {reports: 2}`);
* a recurring job has one row, so it never runs beside itself; one-off rows of one job may run side by side in a queue wider than 1;
* all the work happens in the process that holds the lock, so more processes add no throughput.

It sleeps until the next `run_at` of a queue with room (at least 1 second, at most 5 minutes); `AddJob` wakes it through `pg_notify('lux_jobs')`, which `Listen` hands to it, and so does every job that ends.
On SIGTERM it lets the jobs in flight finish, then stops; a row still marked running when a runner takes the lock was cut off by a kill or a deploy and runs again, so a job runs at least once and should be idempotent.

How a run ends:

* it returns nil: `d` with the response; a one-off job's row is deleted.
* it returns `lux.JobError(msg)` or another 4xx `*lux.Error` (bad opts, a row that is gone): an expected failure, `f` with `ERROR: <msg>`, no retry and nothing in `exceptions_log`; a recurring job runs again at its next time, a one-off job an hour later.
* any other error, a panic or the timeout: `f` with `UNHANDLED: <error>`, `retry_count` up, again after 60 seconds, 60% longer after each next failure (96s, 154s, ...); once it failed `Retries` times it is `x` and runs only when added again. The error goes to `exceptions_log`, described as `job <name>` and tagged `job`, so dboss lists it with the app's exceptions.

### Job log

Every job writes to one file, `jobs.log` (`log/lux_job.log`), which dboss ingests with the app's other files under `./log`: how each run ended (a success with its opts cut to 200 characters) and what `c.Logf` wrote, a line each.

```
2026-11-30T04:30:00Z [verify_domains] checked 12 domains
2026-11-30T04:30:02Z [verify_domains] done
2026-11-30T04:31:00Z [send_report] UNHANDLED: smtp: 421 (attempt 1 of 3, again in 1m)
```

lux opens the file once and only appends to it, because dboss cuts a file's ingested head in place; it never rotates it.

### Viewer

The users in `admin_emails` manage the jobs at `jobs.path`:

| path | |
| --- | --- |
| `GET /lux/jobs` | every job with its queue, schedule, timeout, last run, next run, status and response, a Run button for a job without opts, and the last 100 lines of the job log |
| `GET /lux/jobs/<name>` | the job, Add to queue (with a JSON opts field, filled with their zero values, when the job takes opts) and its last 1000 log lines |
| `POST /lux/jobs/<name>/add` | adds the job (`AddJob`) and shows its page |

A guest is sent to sign in (`auth.path` with `redirect_to`), any other user gets 403.
A page showing a running job reloads itself every 3 seconds; the pages are plain HTML without scripts, with one inline style that carries the CSP nonce.
With `jobs.subdomain: jobs` the viewer answers only on that subdomain (`https://jobs.example.com/lux/jobs`) and is a 404 elsewhere; the admin's session must reach that host (`auth.cookie_domain`), or they sign in there.
An app without `admin_emails` logs a warning when it starts, since nobody can open the viewer (every app has at least `lux_mail`).

## Helpers

Subpackages for what most apps need next to the framework; none of them needs an `App`.

| Package | What |
| --- | --- |
| `lux/random` | `String(n, alphabet)` (`random.Alnum` is `[A-Za-z0-9]`), `Hex(n)`, `URLSafe(n)`, from `crypto/rand` |
| `lux/crypt` | `DeriveKey(secret, purpose)` (HKDF-SHA256, 64 bytes), `Sign`/`Verify` (Lux::Utils::Crypt tokens: HS512 JWT over `{"data", "exp"}`, signed, not encrypted), `Seal`/`Unseal` (AES-256-GCM under a 32-byte key, `v1:` prefix), `HMACSHA1`, `SHA256Hex(s)`, `SHA1Hex(s)` (hex digests) |
| `lux/fetch` | `Get(ctx, url, maxBytes)` for user-supplied URLs: http(s) only, public addresses only (checked at dial time, redirects too; IPv6 prefixes that embed or translate IPv4, i.e. IPv4-compatible, SIIT, NAT64, 6to4 and Teredo, are refused), 3 redirects, 15s; `PublicAddr(ip)`; `NewClient(allow)` is that client dialing only IPs `allow` accepts, `Do(client, req, maxBytes)` sends any request on it (scheme checked, `UserAgent` unless set, a body over `maxBytes` is an error, any status); apps set `fetch.UserAgent` |
| `lux/img` | `Sniff(data)` (PNG, JPEG, GIF, WebP, BMP or AVIF, else `""`), `Ext(kind)`; `Decode(data)` reads PNG, JPEG, GIF (first frame), WebP, BMP and TIFF, upright by their EXIF orientation, up to 60 megapixels (`ErrFormat` for anything else, AVIF and SVG too); `Fit(im, w, h)` scales down into a box, never up; `EncodeWebP(im, quality)`; `ToWebP(data, kind)` is the upload conversion, longest side 1600, nil to keep the original (AVIF, an animation, a small enough WebP, a broken file). Pure Go: build with `-tags nodynamic`, else the WebP library loads a libwebp it finds on the system |
| `lux/cdn` | `Store{R2, Dir, Dev, Prefix, Resizer}`: `Put` stores an image, converted by `img.ToWebP`, under `<dev/>hash/<prefix>/<sha1>.<ext>` on Cloudflare R2, or under `<Dir>/uploads` without R2 keys; `PutObject` stores any file (not only images) under a key you name, same destinations; `PresignPut(key, contentType, expires)` is a query-signed R2 URL a browser PUTs one object to directly (error without R2 keys), `Delete(ctx, key)`, `Head(ctx, key)` and `Get(ctx, key)` remove, check or read an object (`cdn.ErrNotFound` for a missing one in `Get`) (R2, or the local file; a missing object is not a `Delete` error), `KeyFor(url)` is the `PutObject` key behind a URL this store produced (R2 public or local `/uploads/`), false for foreign URLs, and `URL(key)` the reverse, the public address of a key; `PutURL` downloads through `fetch.Get` first; `Own`, `Local` and `Displayable` check URLs users post; `Sized(u, width)` is a sized URL where the store or a known image host (Unsplash, Pexels, imgix, Twitter, Flickr, dicebear) can size it, else `""`, and `Resized(u, width)` falls back to the image proxy `Resizer` (`<Resizer>/w<width>?<url>`) so a foreign host never sees the viewer, or to `u` without one |
| `lux/asset` | for a public dir with a front-end build: `URL(dir, name, dev)` is `/assets/<hashed>` from `<dir>/manifest.json` (read once in production, again on change in development), else `/assets/<name>?v=<mtime>`; `Hashed` the manifest entry, `Tag` the `<script>` or stylesheet `<link>`, `FaviconTags(dir, dev)` the favicon links versioned by the svg's hash; `Serve(w, r, dir)` answers a GET or HEAD for a regular file under `dir` and reports whether it did, for an app that serves its public dir from `app.Before` ahead of its routes: `/assets/<name>.<8 hex>.<ext>` is cached for a year as immutable, any other file drops the `Cache-Control` set before the call |
| `lux/cache` | `Cache` and its stores (see [Cache](#cache)); `LRU`, the byte-bounded in-memory cache under the row cache and the `memory` store; `NewTTL[V](ttl)`, a small map of decoded values that expire |
| `lux/ptr` | `Val(p)`, `NonZero(v)` (nil for the zero value, so a blank field writes NULL), `Unix(t)` for nullable columns; `new(v)` covers the rest |
| `lux/text` | `Lower`, `FirstNonEmpty`, `Cut` (at most n characters), `Truncate` (and `...`), `Int` (the leading integer, Ruby's `to_i`), `SplitList` (entries split on commas and whitespace, no blanks or duplicates), `NormalizeEmail` (lowercased, no whitespace), `PlainEmail` (one bare ASCII address, no display name, comment or quoting), `Slug` (lowercased, runs of other characters than a-z and 0-9 as one `-`) |
| `lux/link` | hosts: `BareHost` (no port, lowercased), `InDomains(host, domains)` (one of them or a subdomain), `SplitHost` (subdomain, registrable domain), `HostPort(host, port)`, `Port(url)`; `SafePath(v)` (a same-site path to redirect to, else `""`); `EscapeForm` (Rack's `escape`, space `+`), `EscapeURIComponent` (space `%20`); `WithQuery(base, pairs...)` (the non-blank `[2]string` pairs appended form-escaped); `FirstValues(url.Values)` |
| `lux/locale` | `New(dir, def, reload)`: the `<topic>/<lang>.txt` or `.yaml` translations behind `c.T`, with `T(lang, key, args...)`, `Load()`, `Keys(topic, lang)` and `Topic(topic, lang)` (see [Locale](#locale)) |
| `lux/jwks` | `Set` (a JWKS document) and its `Signing()` keys by key id, `Key.PublicKey()` (RSA, EC P-256/384/521, a point off the curve refused) |

An app keeps its R2 keys in its own config as ``R2 cdn.R2 `yaml:"r2"` `` and builds the `cdn.Store` value from it where it uploads.

## Testing an app

`lux/luxtest` is the harness lux's own tests run on; it does not import `lux`.

`luxtest.Pool(t, url)` is a pool config for the database at `url`, bound to a fresh schema that is dropped when the test ends, so tests run in parallel on one database.
Build the app on it with `lux.NewWithPoolConfig(cfg, pool)`, then `app.Migrate(ctx)`, which runs its `OnMigrate` steps too.

`luxtest.CheckLocales(t, dir, langs...)` fails the test unless every translation file in `dir` parses, every topic has a file for each of `langs` and every language of a topic ships the same keys ([`locale.Check`](#locale)); it needs no database.

`luxtest.NewBrowser(t, srv)` is an HTTP client with a cookie jar on an `httptest.Server` serving `app.Handler()`.
It reaches that server whatever host a URL names (`http://auth.lvh.me:3000/x`), so host routing and cookie domains work as in a browser, and it does not follow redirects.
`Get(url)`, `Post(url, form)` (adds the `_csrf` field), `API(host, name, body)` (JSON, adds `X-CSRF-Token`) and `Do(req)` answer a `Response{Status, Body, Header, Location}`; `Header` is sent with every request.
The token comes from `luxtest.CSRFPath`, a route the app registers in its tests:

```go
app.Get(luxtest.CSRFPath, func(c *lux.Ctx) error { return c.Text(200, c.CSRF()) })
```

`app.Now()` is the app's clock, UTC at microsecond precision: record timestamps, sessions, sign-in challenges, [KV](#shared-store) expiry and throttles, and job schedules all read it.
App code reads it too, instead of `time.Now()`, wherever a test may want to move time.
`app.SetClock(func() time.Time)` replaces it in a test, so a test moves time instead of sleeping; `nil` goes back to the real time.

`app.WorkJobs(ctx)` runs every due [job](#jobs) here and now, one after another, until none is due, the way the runner would: each row is claimed and how it ended is recorded on it.
Recurring jobs get their rows first, so with `SetClock` a test runs a `Cron` job by moving the clock to its time.
It returns only database errors; a job's failure is on its row (and in `exceptions_log`).

In the test env (`LUX_ENV=test`) mail never leaves the process: `app.SendMail` and the `lux_mail` job append it to `app.SentMail()`, and `app.ClearMail()` empties it.
Mail sent with `c.Mail` arrives there once its job ran:

```go
if err := c.Mail(lux.Message{To: "ana@example.com", Subject: "Hi", HTML: body}); err != nil {
	t.Fatal(err)
}
if err := app.WorkJobs(ctx); err != nil {
	t.Fatal(err)
}
if sent := app.SentMail(); len(sent) != 1 || sent[0].Subject != "Hi" {
	t.Errorf("sent = %+v", sent)
}
```

## Example

```sh
bin/example
```

It creates the `lux_go_example` database on your local Postgres unless it exists, then starts the app (`go run . serve` in `./example`; set `PORT` to move it off 3000).
In development the app migrates and seeds on start (`OnServe`): the dev user with a "Getting started" list and a "Groceries" list shared with Ana Friend (`ana@example.com`), once.
Open http://lvh.me:3000 and sign in with AuthCog (`auth.authcog.com` accepts `lvh.me` with no setup), or use "Continue as Dev User".
In development the header has a Debug toggle: every user, list and todo then gets a `{ }` button that shows its short and full export and the cache stats.

The UI is [Fez](https://github.com/dux/fez) components loaded from GitHub Pages (`https://dux.github.io/fez/dist/fez.min.js`), no build step: `/` renders `views/app/index.html` (`<todo-app>`) in `views/layouts/app.html`, whose head (`views/shared/head.html`, shared with `views/layouts/main.html`) loads `public/app.css` (theme), `public/app.js` (API, translation and time helpers) and `public/fez/*.fez` (`todo-app`, `todo-lists`, `todo-list`, `todo-form`, `list-form`, `app-dialog`, `debug-drawer`, `app-toast`).
Both layouts wrap their content in `<div id="main" class="pjax">` under the same head, so links between `/` and `/about` swap that container through `Fez.pjax` instead of reloading.
A swap keeps the first page's `<head>`, which is why the heads must match; links that leave the app (`/api`, AuthCog sign-in, dev login, the language switch) carry `class="direct"` to load normally.
The head carries the CSRF token in a meta tag; `app.js` sends it with every API call and the logout form.
`app-dialog` is a generic modal: `await Dialog.open(name, props, { title })` mounts any component inside it, which ends it with `Dialog.close(value)` or `Dialog.fail(error)`; Escape and the backdrop resolve `null`.
Clicking a todo opens `todo-form` in it (title, due date, done, delete); clicking the list name opens `list-form` (rename, and delete for the owner).
Exports send times as Unix seconds; the UI converts them with `fromUnix` and sends `updated_at` back as RFC 3339, which the generated `update` compares to the second.
The app speaks English and Croatian (`locale.available: [en, hr]`; `/hr/` switches and the session remembers it), from `config/locales/todo` (the Fez UI, the one `locale.client` topic) and `config/locales/about` (the layout and `/about`, server only); `app/code/locale_test.go` checks both with `luxtest.CheckLocales`.
Both layouts write `<html lang="{{.Locale}}">`; server pages call `{{.T "about.title"}}` (and `.TRaw` once, for a line with `<code>`), and `app.html` preloads `/_lux_/locale/todo/<lang>.json`.
Components call `t('todo.list.left', { count })` straight in templates and methods: the first call of a topic fetches it (from the preload) and renders `''` until it arrives, then `app.js` re-renders every Fez component; a key the topic lacks shows as `[todo.list.left]`.
`t.raw()` is the same for `{@html}`, with the args escaped, and `await loadLocale('todo')` is for code that needs a text outside a render.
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
| `Session`, `CSRF` | the head's `csrf-token` meta tag, `api()` sends `X-CSRF-Token`, the logout form a `_csrf` field |
| `Tx` | `list/clear_done`, `list/delete`, the seed |
| Bulk Bun update, `Invalidate`, `ShortList` | `list/check_all` (`NewUpdate` ... `Returning("ref")`) |
| `Short`, `Full`, `Load` | list owner and members, todo creator (`people`), `debug/export` |
| `Cached`, `Invalidator`, `KeyOf` | `List.Full` caches its todo rows (`"list/todos"`); `Todo.Invalidates` drops them |
| Conflicts | the UI sends `updated_at` on every toggle, todo edit and rename |
| Nullable update | `todo-form` sends `due_at: null` to remove a due date |
| Routes, `Param`, `Text`, `JSON`, `Redirect` | `/l/{ref}`, `/lists/{ref}/text`, `/debug/cache`, `/logout` |
| `c.Var`, `app.Before`, `c.Render`, `partial` | `/` (`views/app/index.html` in `views/layouts/app.html`), `/about` (`views/main/about.haml` in `views/layouts/main.html`), both heads from `views/shared/head.html`; `app/info` reads `app_name` |
| `AsSystem`, `AsUser`, `NewCtx` | `seed` |
| `Main`, `OnSeed`, `OnServe` | `main` and `boot`; `seed` is the `seed` command and runs on every start in development |
| `Job`, `Cron`, `App.Now`, `Logf`, bulk Bun delete | `app/code/jobs.go`: `purge_done` (daily at 04:00 UTC, deletes old done todos and `Invalidate`s their lists) and `list_summary` (on demand, takes a `list_ref`) |
| `admin_emails`, job viewer | the `development` section of `config/config.yaml`; open `/lux/jobs?uref=dev@example.com` |
| Locale, `c.T`, `TRaw`, `/_lux_/locale`, `CheckLocales` | `config/locales/{todo,about}`, `locale.client: [todo]`; `/about` and the layouts (`.T`, `.TRaw`, `.Locale`, `.LocalePath`, the preload), `app/info` (`locales`), `t()` in `public/app.js`, every Fez component but `debug-drawer`, `app/code/locale_test.go` |
| Static files, docs | `public/` (`app.css`, `app.js`, the Fez components); `/api` (off in production) |

## Development

```sh
bin/help     # the scripts
bin/test     # createdb lux_go_test if missing, go vet, go test (args go to go test)
bin/example  # the example app
```

Tests run against local Postgres (`LUX_TEST_DB`, default `postgres:///lux_go_test?host=/tmp`), each in its own schema.
