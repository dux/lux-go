# lux-go

* Library in `./lux`, one topic per file (`db.go` writes, `policy.go` Can/CanSet, `crud.go` generated actions, `page.go` Scope/list, `table.go` numbered pages, `live.go` soft-delete loaders, `pjax.go`, `api.go`, `docs.go` the /api guide).
* `./lux/<pkg>` subpackages (`cdn`, `crypt`, `fetch`, `img`, `ptr`, `random`, `text`, `cache`) are app helpers that need no `App`. Server code shared by 2+ apps belongs here.
* Server only: no browser code lives here. Each app owns its client and speaks the wire contracts the README documents (JSON envelope, `X-CSRF-Token`, `X-Pjax-Layout`, `TablePage`, `manifest.json`).
* `./README.md` is the only reference: read it before changing behavior, and update its section in the same change.
* `./example` is the demo app; a feature the example uses gets a row in the README table "Where each feature is used".
* Tests: `make testdb` once, then `make test` (local Postgres, `LUX_TEST_DB`, a schema per test through `./lux/luxtest`, the harness apps use too); models used by tests live in `./lux/helpers_test.go` and the test file that needs them.
* Consumers build against this checkout through a go.mod `replace` (e.g. `~/dev/web/authcog.com-go`): run their tests after changing exported behavior.
