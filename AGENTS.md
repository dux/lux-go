# lux-go

* Library in `./lux`, one topic per file (`db.go` writes, `hooks.go` the write hooks and `Changed`, `export.go` `Cached` and the `Invalidates` cascade, `deps.go` the `Cached` dependency check, `policy.go` Can/CanSet, `crud.go` generated actions, `page.go` Scope/list, `table.go` numbered pages, `live.go` soft-delete loaders, `locale.go` the request's locale and `c.T`, `pjax.go`, `api.go`, `docs.go` the /api guide, `stream.go` the SSE stream and `Publish`, `debug.go` the verbose log, `dev.go` the dev menu's endpoints).
* Model lifecycle mirrors the lux-fw db plugin (before/after :cud, on_change): `BeforeSave`/`AfterSave` (create and update, by op), `BeforeDelete`/`AfterDelete`, and `lux.Changed(obj, &obj.Field)` as the field monitor. A hook reacting to a field change asks `Changed`; it never re-reads the stored row or parks before-state in model fields.
* `./lux/<pkg>` subpackages (`cdn`, `crypt`, `fetch`, `img`, `locale`, `ptr`, `random`, `text`, `cache`) are app helpers that need no `App`. Server code shared by 2+ apps belongs here.
* Caching: every store implements `cache.Store` and runs `cachetest.Store` in its tests; behaviour on top of the bytes (JSON, `Fetch`, single flight, empty values) lives only in `cache.Cache`, never in a store.
* Translations: `./lux/locale` owns the files and the lookup (`<topic>/<lang>.txt` in the lux-fw format or `.yaml`, one parser per extension); `./lux/locale.go` only picks the request's locale and hands `c.T` to it.
* Server only: no browser code lives here, except `./lux/dev.js`, the development-only dev menu (plain JS, no dependencies, embedded and served by `dev.go`). Each app owns its client and speaks the wire contracts the README documents (JSON envelope, `X-CSRF-Token`, `X-Pjax-Layout`, `TablePage`, `manifest.json`).
* `./README.md` is the only reference: read it before changing behavior, and update its section in the same change.
* `./example` is the demo app; a feature the example uses gets a row in the README table "Where each feature is used".
* Tests: `bin/test` (creates the test database if missing, then `go vet` and `go test`; local Postgres, `LUX_TEST_DB`, a schema per test through `./lux/luxtest`, the harness apps use too); models used by tests live in `./lux/helpers_test.go` and the test file that needs them.
* No Makefile: tasks are scripts in `./bin` (`bin/help` lists them), the convention every lux app follows (README "Commands").
* Consumers build against this checkout through a go.mod `replace` (e.g. `~/dev/web/authcog.com-go`): run their tests after changing exported behavior.
