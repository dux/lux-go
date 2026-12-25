package cdn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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
	if !strings.HasPrefix(u, "/uploads/dev/hash/u-abc/") || !strings.HasSuffix(u, ".webp") || !s.Local(u) || !s.Own(u) {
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

func r2Store(endpoint string) Store {
	return Store{
		R2:       R2{Account: "acc", Key: "AKID", Secret: "s3cr3t", Bucket: "bkt", PublicURL: "https://cdn.example.com/"},
		Dev:      true,
		endpoint: endpoint,
	}
}

func TestPresignPut(t *testing.T) {
	s := r2Store("https://acc.r2.cloudflarestorage.com")
	raw, err := s.PresignPut("tmp/abc/orders.zip", "application/zip", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host != "acc.r2.cloudflarestorage.com" || u.Path != "/bkt/dev/tmp/abc/orders.zip" {
		t.Fatalf("url %q %v", raw, err)
	}
	q := u.Query()
	amzDate := q.Get("X-Amz-Date")
	date := amzDate[:8]
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || q.Get("X-Amz-Expires") != "900" ||
		q.Get("X-Amz-SignedHeaders") != "content-type;host" ||
		q.Get("X-Amz-Credential") != "AKID/"+date+"/auto/s3/aws4_request" {
		t.Fatalf("query %v", q)
	}
	if !strings.Contains(u.RawQuery, "AKID%2F") {
		t.Fatalf("credential slash not escaped: %s", u.RawQuery)
	}

	// recompute independently: canonical query is the sorted raw query without the signature
	rawQ, sig, _ := strings.Cut(u.RawQuery, "&X-Amz-Signature=")
	if len(sig) != 64 {
		t.Fatalf("signature %q", sig)
	}
	canonical := "PUT\n/bkt/dev/tmp/abc/orders.zip\n" + rawQ +
		"\ncontent-type:application/zip\nhost:acc.r2.cloudflarestorage.com\n\ncontent-type;host\nUNSIGNED-PAYLOAD"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + date + "/auto/s3/aws4_request\n" + sha256Hex([]byte(canonical))
	k := []byte("AWS4s3cr3t")
	for _, part := range []string{date, "auto", "s3", "aws4_request"} {
		k = hmacSHA256(k, part)
	}
	if want := fmt.Sprintf("%x", hmacSHA256(k, toSign)); sig != want {
		t.Fatalf("signature %s, want %s", sig, want)
	}

	noType, _ := s.PresignPut("a/b.bin", "", time.Minute)
	if !strings.Contains(noType, "X-Amz-SignedHeaders=host&") {
		t.Fatalf("no content type: %s", noType)
	}
}

func TestPresignPutRejects(t *testing.T) {
	s := r2Store("")
	for _, bad := range []string{"", "../x", "a/../b", "/abs", "A/b"} {
		if _, err := s.PresignPut(bad, "x", time.Minute); err == nil {
			t.Errorf("key %q accepted", bad)
		}
	}
	for _, d := range []time.Duration{0, -time.Second, 8 * 24 * time.Hour} {
		if _, err := s.PresignPut("a/b", "x", d); err == nil {
			t.Errorf("expiry %v accepted", d)
		}
	}
	if _, err := (Store{Dir: t.TempDir()}).PresignPut("a/b", "x", time.Minute); err == nil {
		t.Error("presign without R2 keys")
	}
}

func TestDeleteHeadR2(t *testing.T) {
	objects := map[string]bool{"/bkt/dev/a/b.pdf": true}
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKID/") ||
			!strings.Contains(r.Header.Get("Authorization"), "SignedHeaders=host;x-amz-content-sha256;x-amz-date,") {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.URL.Path == "/bkt/dev/boom":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodHead && objects[r.URL.Path]:
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete:
			if !objects[r.URL.Path] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(objects, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	s, ctx := r2Store(srv.URL), context.Background()

	if ok, err := s.Head(ctx, "a/b.pdf"); !ok || err != nil {
		t.Fatalf("Head existing = %v %v", ok, err)
	}
	if err := s.Delete(ctx, "a/b.pdf"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Head(ctx, "a/b.pdf"); ok || err != nil {
		t.Fatalf("Head deleted = %v %v", ok, err)
	}
	if err := s.Delete(ctx, "a/b.pdf"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
	if _, err := s.Head(ctx, "boom"); err == nil {
		t.Fatal("Head swallowed a 403")
	}
	if err := s.Delete(ctx, "boom"); err == nil {
		t.Fatal("Delete swallowed a 403")
	}
	if err := s.Delete(ctx, "../x"); err == nil || len(auth) != 6 {
		t.Fatalf("bad key reached the network: %v %d", err, len(auth))
	}
}

func TestDeleteHeadLocal(t *testing.T) {
	s, ctx := Store{Dir: t.TempDir(), Dev: true}, context.Background()
	if ok, err := s.Head(ctx, "tmp/x.bin"); ok || err != nil {
		t.Fatalf("Head missing = %v %v", ok, err)
	}
	if _, err := s.PutObject(ctx, "tmp/x.bin", "application/octet-stream", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Head(ctx, "tmp/x.bin"); !ok || err != nil {
		t.Fatalf("Head = %v %v", ok, err)
	}
	if err := s.Delete(ctx, "tmp/x.bin"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.Head(ctx, "tmp/x.bin"); ok {
		t.Fatal("still there after Delete")
	}
	if err := s.Delete(ctx, "tmp/x.bin"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
	if _, err := (Store{}).Head(ctx, "a/b"); err == nil {
		t.Fatal("Head without Dir")
	}
}

func TestKeyFor(t *testing.T) {
	for _, dev := range []bool{false, true} {
		ctx := context.Background()
		local := Store{Dir: t.TempDir(), Dev: dev}
		r2 := r2Store("")
		r2.Dev = dev
		r2.endpoint = ""
		for _, s := range []Store{local, r2} {
			if !s.r2() {
				u, err := s.PutObject(ctx, "hash/abc.pdf", "application/pdf", []byte("x"))
				if err != nil {
					t.Fatal(err)
				}
				if k, ok := s.KeyFor(u); !ok || k != "hash/abc.pdf" {
					t.Errorf("local dev=%v KeyFor(%q) = %q %v", dev, u, k, ok)
				}
				if got, err := s.URL("hash/abc.pdf"); err != nil || got != u {
					t.Errorf("local dev=%v URL = %q %v, want %q", dev, got, err, u)
				}
				continue
			}
			pub := "https://cdn.example.com/hash/abc.pdf"
			if dev {
				pub = "https://cdn.example.com/dev/hash/abc.pdf"
			}
			if k, ok := s.KeyFor(pub); !ok || k != "hash/abc.pdf" {
				t.Errorf("r2 dev=%v KeyFor(%q) = %q %v", dev, pub, k, ok)
			}
			if got, err := s.URL("hash/abc.pdf"); err != nil || got != pub {
				t.Errorf("r2 dev=%v URL = %q %v, want %q", dev, got, err, pub)
			}
			if _, err := s.URL("../x"); err == nil {
				t.Error("URL took a bad key")
			}
			for _, foreign := range []string{
				"https://evil.example.com/hash/abc.pdf", "http://cdn.example.com/hash/abc.pdf",
				"https://cdn.example.com/hash/../x", "https://cdn.example.com/hash/abc.pdf?x=1",
				"https://cdn.example.com/", "/uploads/hash/abc.pdf", "",
			} {
				if k, ok := s.KeyFor(foreign); ok {
					t.Errorf("r2 dev=%v KeyFor(%q) = %q", dev, foreign, k)
				}
			}
		}
		if _, ok := local.KeyFor("https://cdn.example.com/hash/abc.pdf"); ok {
			t.Error("local store claimed an R2 URL")
		}
		if _, ok := local.KeyFor("/uploads/hash/../x"); ok {
			t.Error("local KeyFor accepted ..")
		}
	}
	if _, ok := (Store{Dev: true}).KeyFor("/uploads/hash/abc.pdf"); ok {
		t.Error("dev store claimed a non-dev key")
	}
}

func TestGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKID/"):
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		case r.URL.Path == "/bkt/dev/a/b.zip":
			_, _ = w.Write([]byte("zip bytes"))
		case r.URL.Path == "/bkt/dev/boom":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s, ctx := r2Store(srv.URL), context.Background()
	if data, err := s.Get(ctx, "a/b.zip"); err != nil || string(data) != "zip bytes" {
		t.Fatalf("Get = %q %v", data, err)
	}
	if _, err := s.Get(ctx, "a/none.zip"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Get(ctx, "boom"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("403: %v", err)
	}
	if _, err := s.Get(ctx, "../x"); err == nil {
		t.Fatal("bad key accepted")
	}

	local := Store{Dir: t.TempDir()}
	if _, err := local.Get(ctx, "x/y.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("local missing: %v", err)
	}
	if _, err := local.PutObject(ctx, "x/y.bin", "application/octet-stream", []byte("local")); err != nil {
		t.Fatal(err)
	}
	if data, err := local.Get(ctx, "x/y.bin"); err != nil || string(data) != "local" {
		t.Fatalf("local Get = %q %v", data, err)
	}
}
