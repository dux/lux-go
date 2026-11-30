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

func TestExportNestsUsers(t *testing.T) {
	app := newApp(t, nil, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	p := createProject(t, app, ann, "Alpha", bob)
	c := system(app)

	small := exportJSON(t)(p.Export(c, false))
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
	full := exportJSON(t)(p.Export(c, true))
	if _, ok := full["description"]; !ok || len(full) != 5 {
		t.Errorf("full export = %v", full)
	}
	v, err := p.Export(c, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if !strings.HasPrefix(string(raw), `{"ref":"`+p.Ref+`","name":"Alpha"`) {
		t.Errorf("ref is not first: %s", raw)
	}

	ann.Name = "Ann Renamed"
	if err := as(app, ann).Update(ann); err != nil {
		t.Fatal(err)
	}
	again := exportJSON(t)(p.Export(c, false))
	if got := again["creator"].(map[string]any)["name"]; got != "Ann Renamed" {
		t.Errorf("creator name after update = %v", got)
	}

	if err := system(app).Delete(ann); err != nil {
		t.Fatal(err)
	}
	if gone := exportJSON(t)(p.Export(c, false)); gone["creator"] != nil {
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
	var projects []*Project
	err := c.DB().NewSelect().Model(&projects).Order("name").Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	app.RowCache().Clear()
	counter.n.Store(0)

	exportList := func() []map[string]any {
		t.Helper()
		items, err := ExportList(c, projects, false)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(items)
		if err != nil {
			t.Fatal(err)
		}
		var list []map[string]any
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	// P0 loads Ann and P1 loads Bob; every later project finds both in the row cache
	list := exportList()
	if n := counter.n.Load(); n != 2 {
		t.Errorf("user queries = %d, want 2", n)
	}
	if len(list) != 20 || list[0]["owner"].(map[string]any)["name"] != "Ann" || list[1]["creator"].(map[string]any)["name"] != "Bob" {
		t.Errorf("list = %v", list)
	}

	counter.n.Store(0)
	exportList()
	if n := counter.n.Load(); n != 0 {
		t.Errorf("warm cache user queries = %d, want 0", n)
	}
	empty, err := ExportList[Project](c, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(empty); string(raw) != "[]" {
		t.Errorf("empty list = %s", raw)
	}
}

func TestListenInvalidatesOtherProcess(t *testing.T) {
	writer := newApp(t, nil, nil)
	reader := openApp(t, writer.Config, writer.pool.Config()) // second process: same database, own cache
	Register[User](reader, "user")
	Register[Project](reader, "project")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reader.Listen(ctx)

	ann := createUser(t, writer, "ann@example.com", "Ann")
	p := createProject(t, writer, ann, "Alpha", ann)
	c := system(reader)
	if got := exportJSON(t)(p.Export(c, false))["owner"].(map[string]any)["name"]; got != "Ann" {
		t.Fatalf("owner = %v", got)
	}
	waitListening(t, writer.pool)

	ann.Name = "Ann Renamed"
	if err := system(writer).Update(ann); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := exportJSON(t)(p.Export(c, false))["owner"].(map[string]any)["name"]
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
