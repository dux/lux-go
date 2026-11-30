package cdn

import (
	"bytes"
	"context"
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

// Sized matches hosts by parsed hostname; what no known host serves goes through the resizer,
// never straight to its host.
func TestSizedAndResized(t *testing.T) {
	s := Store{R2: R2{PublicURL: "https://cdn.example.com"}, Resizer: "https://resizer.example.com/r"}
	local := "/uploads/dev/hash/u-abc123/" + strings.Repeat("0f", 20) + ".png"
	for in, want := range map[string]string{
		local: local,
		"https://api.dicebear.com/9.x/initials/svg?seed=a": "https://api.dicebear.com/9.x/initials/svg?seed=a",
		"https://cdn.example.com/hash/u-a/x.png":           "https://cdn.example.com/hash/u-a/x.png",
		"https://images.unsplash.com/photo-1?ixid=1":       "https://images.unsplash.com/photo-1?w=256",
		"https://pbs.twimg.com/media/x.jpg?name=orig":      "https://pbs.twimg.com/media/x.jpg?format=jpg&name=small",
		"https://live.staticflickr.com/1/x.jpg":            "https://live.staticflickr.com/1/x.jpg",
		"https://evil.example/x?dicebear.com":              "",
		"https://evil.example/x?u=.unsplash.com/":          "",
		"https://dicebear.com.evil.example/x.png":          "",
		"https://cdn.example.com.evil.example/x.png":       "",
		"https://evil.example/pbs.twimg.com/x.jpg":         "",
		"/uploads/x?usr_logout=1":                          "",
		"/bye":                                             "",
	} {
		if got := s.Sized(in, 256); got != want {
			t.Errorf("Sized(%q) = %q, want %q", in, got, want)
		}
	}
	if got := s.Sized("https://pbs.twimg.com/x.jpg", 1300); got != "https://pbs.twimg.com/x.jpg?format=jpg&name=large" {
		t.Errorf("Sized large = %q", got)
	}
	if got := s.Resized("https://evil.example/LOGO.SVG?x=1", 256); got != "https://resizer.example.com/r/w256?evil.example%2FLOGO.SVG%3Fx%3D1" {
		t.Errorf("Resized foreign = %q", got)
	}
	if got := (Store{}).Resized("https://evil.example/x.png", 256); got != "https://evil.example/x.png" {
		t.Errorf("Resized without a Resizer = %q", got)
	}
	if got := s.Resized(local, 256); got != local {
		t.Errorf("Resized local = %q", got)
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

func TestPutObjectLocal(t *testing.T) {
	dir := t.TempDir()
	s := Store{Dir: dir, Dev: true}
	u, err := s.PutObject(context.Background(), "hash/abc.pdf", "application/pdf", []byte("pdf"))
	if err != nil || u != "/uploads/dev/hash/abc.pdf" {
		t.Fatalf("got %q %v", u, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "uploads", "dev", "hash", "abc.pdf")); err != nil || string(b) != "pdf" {
		t.Fatalf("file %q %v", b, err)
	}
	for _, bad := range []string{"", "../x", "hash/../x", "/abs", "hash//x", "Hash/x"} {
		if _, err := s.PutObject(context.Background(), bad, "x", nil); err == nil {
			t.Errorf("key %q accepted", bad)
		}
	}
}
