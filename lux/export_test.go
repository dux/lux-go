package lux

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type userQueryCounter struct{ n atomic.Int32 }

func (q *userQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, `FROM "users"`) {
		q.n.Add(1)
	}
	return ctx
}

func (*userQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestExportComposesNestedSmallExports(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	p := createProject(t, app, ann, "Alpha", bob)
	c := system(app)

	small := exportJSON(t, c.Export(p))
	wantCreator := map[string]any{"ref": ann.Ref, "name": "Ann", "email": "ann@example.com", "avatar": ""}
	if !reflect.DeepEqual(small["creator"], wantCreator) {
		t.Errorf("creator = %v, want %v", small["creator"], wantCreator)
	}
	if owner := small["owner"].(map[string]any); owner["name"] != "Bob" || len(owner) != 4 {
		t.Errorf("owner = %v", owner)
	}
	if _, ok := small["description"]; ok || small["ref"] != p.Ref || len(small) != 4 {
		t.Errorf("small export = %v", small)
	}
	full := exportJSON(t, c.ExportFull(p))
	if _, ok := full["description"]; !ok || len(full) != 5 {
		t.Errorf("full export = %v", full)
	}
	raw, _ := json.Marshal(c.Export(p))
	if !strings.HasPrefix(string(raw), `{"ref":"`+p.Ref+`","name":"Alpha"`) {
		t.Errorf("ref is not first: %s", raw)
	}

	// the project's own entry stays cached; the creator is composed from its own fresh entry
	hits := app.Cache().Stats().Hits
	ann.Name = "Ann Renamed"
	actor := app.NewCtx(context.Background())
	actor.userRef = ann.Ref
	if err := actor.Update(ann); err != nil {
		t.Fatal(err)
	}
	again := exportJSON(t, c.Export(p))
	if got := again["creator"].(map[string]any)["name"]; got != "Ann Renamed" {
		t.Errorf("creator name after update = %v", got)
	}
	if app.Cache().Stats().Hits <= hits {
		t.Error("project export was not served from the cache")
	}

	if err := system(app).Delete(ann); err != nil {
		t.Fatal(err)
	}
	if gone := exportJSON(t, c.Export(p)); gone["creator"] != nil {
		t.Errorf("deleted creator = %v, want null", gone["creator"])
	}
}

func TestExportListBatchesNestedLoads(t *testing.T) {
	counter := &userQueryCounter{}
	app := newApp(t, func(pc *pgxpool.Config) { pc.ConnConfig.Tracer = counter }, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	for i := range 20 {
		owner := ann
		if i%2 == 1 {
			owner = bob
		}
		createProject(t, app, owner, fmt.Sprintf("P%d", i), owner)
	}
	c := system(app)
	projects, err := Select[Project](c, "ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	app.Cache().Clear()
	counter.n.Store(0)

	var list []map[string]any
	raw, err := json.Marshal(ExportList(c, projects, false))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if n := counter.n.Load(); n != 1 {
		t.Errorf("user queries = %d, want 1", n)
	}
	if len(list) != 20 || list[0]["owner"].(map[string]any)["name"] != "Ann" || list[1]["creator"].(map[string]any)["name"] != "Bob" {
		t.Errorf("list = %v", list)
	}

	counter.n.Store(0)
	if _, err := json.Marshal(ExportList(c, projects, false)); err != nil {
		t.Fatal(err)
	}
	if n := counter.n.Load(); n != 0 {
		t.Errorf("warm cache user queries = %d, want 0", n)
	}
	if raw, _ := json.Marshal(ExportList[Project](c, nil, false)); string(raw) != "[]" {
		t.Errorf("empty list = %s", raw)
	}
}

type node struct {
	Record
	ParentRef string `db:"parent_ref"`
}

func (n *node) Export(e *Export)     { Ref[node](e, "parent", n.ParentRef) }
func (*node) Can(*Ctx, Action) error { return nil }

func TestExportCycleStopsAtDepth(t *testing.T) {
	app := newApp(t, nil, func(a *App) { Register[node](a, "node", "nodes") })
	n := &node{Record: Record{Ref: "loop"}, ParentRef: "loop"}
	if err := system(app).Create(n); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(system(app).Export(n))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ref":"loop","parent":{"ref":"loop","parent":{"ref":"loop","parent":{"ref":"loop","parent":{"ref":"loop"}}}}}`
	if string(raw) != want {
		t.Errorf("cycle export =\n%s\nwant\n%s", raw, want)
	}
}

func TestListenInvalidatesOtherProcess(t *testing.T) {
	writer := newApp(t, nil, nil)
	reader := NewWithPool(writer.Config, writer.DB()) // second process: same database, own cache
	Register[User](reader, "user", "users")
	Register[Project](reader, "project", "projects")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reader.Listen(ctx)

	ann := createUser(t, writer, "ann@example.com", "Ann")
	p := createProject(t, writer, ann, "Alpha", ann)
	c := system(reader)
	if got := exportJSON(t, c.Export(p))["owner"].(map[string]any)["name"]; got != "Ann" {
		t.Fatalf("owner = %v", got)
	}
	waitListening(t, writer.DB())

	ann.Name = "Ann Renamed"
	if err := system(writer).Update(ann); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := exportJSON(t, c.Export(p))["owner"].(map[string]any)["name"]
		if got == "Ann Renamed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reader still shows %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitListening waits until a session of this database has run LISTEN lux_cache.
func waitListening(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for range 200 {
		var n int
		err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query = 'LISTEN lux_cache'`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("listener never subscribed")
}

// An export built from an object read before an update must not land in the cache.
func TestStaleObjectExportIsNotCached(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	p := createProject(t, app, ann, "Alpha", ann)
	c := as(app, ann)
	stale, err := Find[Project](c, p.Ref)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := Find[Project](c, p.Ref)
	fresh.Name = "Beta"
	if err := c.Update(fresh); err != nil {
		t.Fatal(err)
	}
	if got := exportJSON(t, c.Export(stale))["name"]; got != "Alpha" {
		t.Errorf("stale object export = %v, want its own Alpha", got)
	}
	reloaded, _ := Find[Project](c, p.Ref)
	if got := exportJSON(t, c.Export(reloaded))["name"]; got != "Beta" {
		t.Errorf("reloaded export = %v, want Beta", got)
	}
	if got := exportJSON(t, c.Export(fresh))["name"]; got != "Beta" {
		t.Errorf("updated object export = %v, want Beta", got)
	}
}
