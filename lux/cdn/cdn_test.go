package cdn

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestLocal(t *testing.T) {
	sum := strings.Repeat("0f", 20)
	userOnly := Store{Prefix: regexp.MustCompile(`^u-[a-z0-9]+(/avatar)?$`)}
	for v, want := range map[string][2]bool{ // {default prefix, userOnly}
		"/uploads/dev/hash/u-abc123/" + sum + ".png":           {true, true},
		"/uploads/hash/u-abc123/avatar/" + sum + ".avif":       {true, true},
		"/uploads/hash/u-abc123/" + sum + ".jpg":               {true, true},
		"/uploads/dev/hash/realm/" + sum + ".png":              {true, false},
		"/uploads/x?usr_logout=1":                              {false, false},
		"/uploads/../bye":                                      {false, false},
		"/uploads/dev/hash/u-abc123/../../../bye":              {false, false},
		"/uploads/dev/hash/../" + sum + ".png":                 {false, false},
		"/uploads/dev/hash/u-abc123/" + sum + ".png?x=1":       {false, false},
		"/uploads/dev/hash/u-abc123/" + sum + ".svg":           {false, false},
		"/uploads/dev/hash/u-ABC/" + sum + ".png":              {false, false},
		"//uploads/dev/hash/u-abc123/" + sum + ".png":          {false, false},
		"https://example.com/uploads/hash/u-a/" + sum + ".png": {false, false},
	} {
		for i, s := range []Store{{}, userOnly} {
			if s.Local(v) != want[i] {
				t.Errorf("store %d: Local(%q) = %v", i, v, !want[i])
			}
			if s.Displayable(v) != (want[i] || strings.HasPrefix(v, "https://")) {
				t.Errorf("store %d: Displayable(%q) = %v", i, v, !want[i])
			}
		}
	}

	// with R2 configured uploads live on the CDN: no local path counts
	r2 := Store{R2: R2{Key: "key", Secret: "secret", PublicURL: "https://cdn.example.com/"}}
	if v := "/uploads/dev/hash/u-abc123/" + sum + ".png"; r2.Local(v) || r2.Displayable(v) || r2.Own(v) {
		t.Errorf("local path accepted with R2 configured: %q", v)
	}
	if !r2.Own("https://cdn.example.com/hash/u-a/" + sum + ".png") {
		t.Error("R2 URL is not Own")
	}
}

func TestPutLocal(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	s := Store{Dir: t.TempDir(), Dev: true}
	u, err := s.Put(t.Context(), buf.Bytes(), "u-abc")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "/uploads/dev/hash/u-abc/") || !s.Local(u) || !s.Own(u) {
		t.Fatalf("Put = %q", u)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, strings.TrimPrefix(u, "/"))); err != nil {
		t.Fatalf("stored file: %v", err)
	}
	if _, err := s.Put(t.Context(), []byte("<svg/>"), "u-abc"); err == nil {
		t.Fatal("Put stored a non-image")
	}
	if again, _ := s.PutURL(t.Context(), " "+u+" ", "u-abc", 1024); again != u {
		t.Fatalf("PutURL of an own URL = %q, want it unchanged", again)
	}
}
