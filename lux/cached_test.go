package lux

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/uptrace/bun"
)

type drive struct {
	bun.BaseModel `bun:"table:drives"`
	Record
	Name string `bun:"name"`
}

type folder struct {
	bun.BaseModel `bun:"table:folders"`
	Record
	DriveRef string `bun:"drive_ref"`
	Name     string `bun:"name"`
}

type file struct {
	bun.BaseModel `bun:"table:files"`
	Record
	FolderRef string `bun:"folder_ref"`
	Name      string `bun:"name"`
}

type folderJSON struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
}

type folderFullJSON struct {
	folderJSON
	Files []string `json:"files"`
}

var folderBuilds atomic.Int32

func (f *folder) Short(*Ctx) (any, error) { return folderJSON{Ref: f.Ref, Name: f.Name}, nil }

func (f *folder) Full(c *Ctx) (any, error) {
	files, err := Cached(c, "folder/files", []Model{f}, func(ctx context.Context) ([]*file, error) {
		folderBuilds.Add(1)
		var files []*file
		err := c.DB().NewSelect().Model(&files).Where("folder_ref = ?", f.Ref).OrderExpr("created_at DESC, ref DESC").Scan(ctx)
		return files, err
	})
	if err != nil {
		return nil, err
	}
	out := folderFullJSON{folderJSON: folderJSON{Ref: f.Ref, Name: f.Name}, Files: []string{}}
	for _, x := range files {
		out.Files = append(out.Files, x.Name)
	}
	return out, nil
}

func (*folder) Can(*Ctx, Action) error { return nil }

func (f *folder) Invalidates() []Key { return []Key{KeyOf[drive](f.DriveRef)} }

func (f *folder) Includes() []Key { return []Key{KeyOf[drive](f.DriveRef)} }

func (f *file) Short(*Ctx) (any, error) { return folderJSON{Ref: f.Ref, Name: f.Name}, nil }

func (f *file) Full(c *Ctx) (any, error) { return f.Short(c) }

func (*file) Can(*Ctx, Action) error { return nil }

func (f *file) Invalidates() []Key { return []Key{KeyOf[folder](f.FolderRef)} }

func (f *file) Includes() []Key { return []Key{KeyOf[folder](f.FolderRef)} }

func (f *file) Channels() []string { return []string{"folder:" + f.FolderRef} }

func (d *drive) Short(*Ctx) (any, error) { return folderJSON{Ref: d.Ref, Name: d.Name}, nil }
func (d *drive) Full(*Ctx) (any, error)  { return folderJSON{Ref: d.Ref, Name: d.Name}, nil }

func (*drive) Can(*Ctx, Action) error { return nil }

func registerFolders(a *App) {
	Register[drive](a, "drive")
	Register[folder](a, "folder")
	Register[file](a, "file")
}

// filesKey is the cache key of f's file list.
func filesKey(app *App, f *folder) string {
	key, _, _ := app.cachedEntry("folder/files", []Model{f})
	return key
}

// folderFiles is the file names of f's full export.
func folderFiles(t *testing.T, c *Ctx, f *folder) []string {
	t.Helper()
	files := []string{}
	for _, name := range exportJSON(t)(f.Full(c))["files"].([]any) {
		files = append(files, name.(string))
	}
	return files
}

// freshFiles reads the folder anew, then lists its files.
func freshFiles(t *testing.T, c *Ctx, ref string) []string {
	t.Helper()
	f, err := Find[folder](c, ref)
	if err != nil {
		t.Fatal(err)
	}
	return folderFiles(t, c, f)
}

func TestCachedAndInvalidates(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	c := system(app)
	ctx := context.Background()
	F, G := &folder{Name: "F"}, &folder{Name: "G"}
	for _, f := range []*folder{F, G} {
		if err := c.Create(f); err != nil {
			t.Fatal(err)
		}
	}
	newFile := func(c *Ctx, ref, folderRef, name string) *file {
		t.Helper()
		x := &file{Record: Record{Ref: ref}, FolderRef: folderRef, Name: name}
		if err := c.Create(x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	expect := func(ref string, want ...string) {
		t.Helper()
		if got := freshFiles(t, c, ref); !slices.Equal(got, want) {
			t.Fatalf("files = %v, want %v", got, want)
		}
	}
	key := filesKey(app, F)

	a := newFile(c, "file-a", F.Ref, "a")
	newFile(c, "file-b", F.Ref, "b")
	builds := folderBuilds.Load()
	expect(F.Ref, "b", "a")
	expect(F.Ref, "b", "a")
	if n := folderBuilds.Load() - builds; n != 1 {
		t.Errorf("builds = %d, want 1", n)
	}
	if _, ok := app.RowCache().Get(key); !ok {
		t.Error("folder files are not cached")
	}

	a.Name = "A2"
	if err := c.Update(a); err != nil {
		t.Fatal(err)
	}
	expect(F.Ref, "b", "A2")

	fc := newFile(c, "file-c", F.Ref, "c")
	expect(F.Ref, "c", "b", "A2")

	expect(G.Ref)
	fc.FolderRef = G.Ref
	if err := c.Update(fc); err != nil {
		t.Fatal(err)
	}
	expect(F.Ref, "b", "A2")
	expect(G.Ref, "c")

	if err := c.Delete(a); err != nil {
		t.Fatal(err)
	}
	expect(F.Ref, "b")

	boom := errors.New("boom")
	err := Tx(c, func(c *Ctx) error {
		newFile(c, "file-d", F.Ref, "d")
		if got := freshFiles(t, c, F.Ref); !slices.Contains(got, "d") {
			t.Errorf("files inside the tx = %v, want d", got)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx err = %v", err)
	}
	expect(F.Ref, "b")

	var stale folder
	if err := c.DB().NewSelect().Model(&stale).Where("ref = ?", F.Ref).Scan(ctx); err != nil {
		t.Fatal(err)
	}
	newFile(c, "file-e", F.Ref, "e")
	if got := folderFiles(t, c, &stale); !slices.Contains(got, "e") {
		t.Errorf("stale folder files = %v, want e", got)
	}
	if _, ok := app.RowCache().Get(key); ok {
		t.Error("files built from a folder read before a write were cached")
	}
	expect(F.Ref, "e", "b")
	if _, ok := app.RowCache().Get(key); !ok {
		t.Error("files of a fresh folder read are not cached")
	}
}

func TestCachedDropInOtherProcess(t *testing.T) {
	writer := newApp(t, nil, registerFolders)
	reader := openApp(t, writer.Config, writer.pool.Config()) // second process: same database, own cache
	registerFolders(reader)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reader.Listen(ctx)

	F := &folder{Name: "F"}
	if err := system(writer).Create(F); err != nil {
		t.Fatal(err)
	}
	c := system(reader)
	if got := freshFiles(t, c, F.Ref); len(got) != 0 {
		t.Fatalf("files = %v", got)
	}
	if _, ok := reader.RowCache().Get(filesKey(reader, F)); !ok {
		t.Fatal("reader did not cache the folder files")
	}
	waitListening(t, writer.pool)

	if err := system(writer).Create(&file{FolderRef: F.Ref, Name: "new"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := freshFiles(t, c, F.Ref)
		if slices.Contains(got, "new") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reader still shows %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// mustCreate creates every object with c, failing the test on the first error.
func mustCreate(t *testing.T, c *Ctx, objs ...Model) {
	t.Helper()
	for _, obj := range objs {
		if err := c.Create(obj); err != nil {
			t.Fatal(err)
		}
	}
}

func mustUpdate(t *testing.T, c *Ctx, obj Model) {
	t.Helper()
	if err := c.Update(obj); err != nil {
		t.Fatal(err)
	}
}

func TestCachedEntriesByNameAndDeps(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	c := system(app)
	F := &folder{Name: "F"}
	mustCreate(t, c, F)
	ann := createUser(t, app, "ann@example.com", "Ann")
	builds := map[string]int{}
	read := func(name string, deps ...Model) {
		t.Helper()
		_, err := Cached(c, name, deps, func(context.Context) (int, error) {
			builds[name]++
			return 0, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	readAll := func() {
		t.Helper()
		read("a", F)
		read("b", F)
		read("w", F, ann)
	}
	expect := func(a, b, w int) {
		t.Helper()
		if builds["a"] != a || builds["b"] != b || builds["w"] != w {
			t.Fatalf("builds = %v, want a %d b %d w %d", builds, a, b, w)
		}
	}

	readAll()
	readAll()
	expect(1, 1, 1)

	ann.Name = "Ann B"
	mustUpdate(t, c, ann)
	readAll()
	expect(1, 1, 2) // only the entry on the user

	mustCreate(t, c, &file{FolderRef: F.Ref, Name: "x"})
	F, err := Find[folder](c, F.Ref) // read after the write, so its entries cache again
	if err != nil {
		t.Fatal(err)
	}
	readAll()
	readAll()
	expect(2, 2, 3) // every entry on the folder
}

func TestCachedDropsCascade(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	c := system(app)
	D1, D2 := &drive{Name: "D1"}, &drive{Name: "D2"}
	mustCreate(t, c, D1, D2)
	F, G := &folder{Name: "F", DriveRef: D1.Ref}, &folder{Name: "G", DriveRef: D2.Ref}
	mustCreate(t, c, F, G)
	var builds atomic.Int32
	// driveFiles is the names of the files in the drive's folders, cached on the drive alone:
	// the folders and files it reads drop it through their Invalidates.
	driveFiles := func(ref string) []string {
		t.Helper()
		d, err := Find[drive](c, ref)
		if err != nil {
			t.Fatal(err)
		}
		names, err := Cached(c, "drive/files", []Model{d}, func(ctx context.Context) ([]string, error) {
			builds.Add(1)
			var folders []*folder
			if err := c.DB().NewSelect().Model(&folders).Where("drive_ref = ?", d.Ref).Scan(ctx); err != nil {
				return nil, err
			}
			names := []string{}
			for _, f := range folders {
				var files []*file
				if err := c.DB().NewSelect().Model(&files).Where("folder_ref = ?", f.Ref).Scan(ctx); err != nil {
					return nil, err
				}
				for _, x := range files {
					names = append(names, x.Name)
				}
			}
			slices.Sort(names)
			return names, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	expect := func(ref string, want ...string) {
		t.Helper()
		if got := driveFiles(ref); !slices.Equal(got, append([]string{}, want...)) {
			t.Fatalf("drive files = %v, want %v", got, want)
		}
	}

	x := &file{FolderRef: F.Ref, Name: "x"}
	mustCreate(t, c, x)
	expect(D1.Ref, "x")
	n := builds.Load()
	expect(D1.Ref, "x")
	if builds.Load() != n {
		t.Error("drive files are not cached")
	}

	x.Name = "x2" // file -> folder -> drive
	mustUpdate(t, c, x)
	expect(D1.Ref, "x2")

	expect(D2.Ref)
	x.FolderRef = G.Ref // a move drops the old chain and the new one
	mustUpdate(t, c, x)
	expect(D1.Ref)
	expect(D2.Ref, "x2")

	G.DriveRef = D1.Ref
	mustUpdate(t, c, G)
	expect(D1.Ref, "x2")
	expect(D2.Ref)

	if _, err := c.DB().NewUpdate().Table("files").Set("name = 'x3'").Where("ref = ?", x.Ref).Exec(c.Context()); err != nil {
		t.Fatal(err)
	}
	if err := Invalidate[file](app, x.Ref); err != nil {
		t.Fatal(err)
	}
	expect(D1.Ref, "x3")
}

func TestCachedChecksWhatTheBuildReads(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	c := system(app)
	F := &folder{Name: "F"}
	mustCreate(t, c, F)
	ann := createUser(t, app, "ann@example.com", "Ann")
	build := func(ctx context.Context) (string, error) {
		users, err := Load[User](c.App.NewCtx(ctx), []string{ann.Ref})
		return users[ann.Ref].Name, err
	}

	_, err := Cached(c, "folder/owner", []Model{F}, build)
	if err == nil || !strings.Contains(err.Error(), `Cached "folder/owner" read user/`+ann.Ref) {
		t.Fatalf("err = %v, want the unchecked user read", err)
	}
	if name, err := Cached(c, "folder/owner", []Model{F, ann}, build); err != nil || name != "Ann" {
		t.Fatalf("with the user as a dep: %q, %v", name, err)
	}
}

func TestLoadBatchesThroughRowCache(t *testing.T) {
	counter := &userQueryCounter{}
	app := newApp(t, func(pc *pgxpool.Config) { pc.ConnConfig.Tracer = counter }, nil)
	ann := createUser(t, app, "ann@example.com", "Ann")
	bob := createUser(t, app, "bob@example.com", "Bob")
	c := system(app)
	app.RowCache().Clear()
	refs := []string{ann.Ref, bob.Ref, ann.Ref, "", "missing"}

	counter.n.Store(0)
	users, err := Load[User](c, refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[ann.Ref].Name != "Ann" || users[bob.Ref].Name != "Bob" {
		t.Errorf("users = %v", users)
	}
	if n := counter.n.Load(); n != 1 {
		t.Errorf("user queries = %d, want 1", n)
	}

	counter.n.Store(0)
	again, err := Load[User](c, refs[:4]) // "missing" has no row to cache, so it would query again
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 2 || again[ann.Ref].Email != "ann@example.com" {
		t.Errorf("cached users = %v", again)
	}
	if n := counter.n.Load(); n != 0 {
		t.Errorf("warm cache user queries = %d, want 0", n)
	}
}
