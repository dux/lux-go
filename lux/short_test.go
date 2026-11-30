package lux

import (
	"reflect"
	"testing"
)

func TestAPIAnswerIncludesWhatTheExportsName(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	createUser(t, app, "ann@example.com", "Ann")
	c := system(app)
	d := &drive{Name: "D"}
	mustCreate(t, c, d)
	f := &folder{Name: "F", DriveRef: d.Ref}
	mustCreate(t, c, f)
	x := &file{Name: "x", FolderRef: f.Ref}
	mustCreate(t, c, x)

	status, body := call(t, app, "ann@example.com", "file/show", `{"ref":"`+x.Ref+`"}`)
	if status != 200 {
		t.Fatalf("file/show: %d %s", status, body)
	}
	// the folder the file names, and the drive the folder names in turn
	want := map[string]any{
		"folder": map[string]any{f.Ref: map[string]any{"ref": f.Ref, "name": "F"}},
		"drive":  map[string]any{d.Ref: map[string]any{"ref": d.Ref, "name": "D"}},
	}
	if got := decode(t, body)["include"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("include = %v, want %v", got, want)
	}

	// an object named twice comes once; an object without Includes names nothing
	c = app.NewCtx(t.Context())
	y := &file{Name: "y", FolderRef: f.Ref}
	if _, err := ShortList(c, []*file{x, y}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Included()
	if err != nil {
		t.Fatal(err)
	}
	if len(got["folder"]) != 1 || len(got["drive"]) != 1 {
		t.Fatalf("included = %v, want one folder and one drive", got)
	}
	c = app.NewCtx(t.Context())
	if _, err := Full(c, d); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Included(); got != nil {
		t.Fatalf("a drive includes nothing, got %v", got)
	}
}

// c.Include adds keys an export names without Includes; they resolve like the others.
func TestIncludeAddsKeys(t *testing.T) {
	app := newApp(t, nil, registerFolders)
	c := system(app)
	d := &drive{Name: "D"}
	mustCreate(t, c, d)
	c = app.NewCtx(t.Context())
	c.Include(KeyOf[drive](d.Ref), KeyOf[drive](d.Ref), KeyOf[drive]("not a ref"))
	got, err := c.Included()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got["drive"]) != 1 || got["drive"][d.Ref] == nil {
		t.Fatalf("included = %v, want the drive once", got)
	}
}

// <model>/shorts answers what the caller may read, in the order asked, each once.
func TestShortsActionKeepsReadableRefs(t *testing.T) {
	app, ann, bob := apiApp(t)
	c := system(app)
	mine := &Project{Name: "Mine", OwnerRef: ann.Ref}
	theirs := &Project{Name: "Theirs", OwnerRef: bob.Ref}
	mustCreate(t, c, mine, theirs)

	status, body := call(t, app, "ann@example.com", "project/shorts", `{"refs":["`+theirs.Ref+`","`+mine.Ref+`","nope","`+mine.Ref+`"]}`)
	if status != 200 {
		t.Fatalf("project/shorts = %d %s", status, body)
	}
	items := decode(t, body)["data"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "Mine" {
		t.Errorf("shorts = %v, want Mine alone", items)
	}
}
