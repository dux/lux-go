// Package cdn stores uploaded images by content hash on Cloudflare R2, or under the static dir
// when no R2 keys are configured (development).
package cdn

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dux/lux-go/lux"
	"github.com/dux/lux-go/lux/fetch"
	"github.com/dux/lux-go/lux/img"
	"github.com/dux/lux-go/lux/link"
)

// LocalDir is the dir under Store.Dir that holds local uploads, served at /uploads/...
const LocalDir = "uploads"

// R2 is the bucket config, the `r2:` section of an app config.
type R2 struct {
	Account   string `yaml:"account"`
	Key       string `yaml:"key"`
	Secret    string `yaml:"secret"`
	Bucket    string `yaml:"bucket"`
	PublicURL string `yaml:"public_url"`
}

// Store is where Put writes. It is a value: build it from the app config when needed.
type Store struct {
	R2  R2
	Dir string // the static dir; local uploads go to <Dir>/uploads
	Dev bool   // keys start with dev/, so development files never mix with production ones
	// Prefix matches the whole prefix of a local upload path (the prefix Put was called with);
	// nil accepts lowercase [a-z0-9-] segments. It must not admit "." or "/" runs.
	Prefix *regexp.Regexp
	// Resizer is the image proxy Resized falls back to, called as
	// <Resizer>/w<width>?<url without https://>; "" = none.
	Resizer string
}

var (
	r2Client = &http.Client{Timeout: 30 * time.Second}
	// localPath is a path storeLocal writes: <dev/>hash/<prefix>/<sha1>.<ext>
	localPath     = regexp.MustCompile(`^/` + LocalDir + `/(?:dev/)?hash/(.+)/[0-9a-f]{40}\.(?:png|jpg|gif|webp|bmp|avif)$`)
	defaultPrefix = regexp.MustCompile(`^[a-z0-9-]+(?:/[a-z0-9-]+)*$`)
)

// Put stores an image under <dev/>hash/<prefix>/<sha1>.<ext> (Ruby's Cdn.upload_hash) and returns
// its public URL: on R2 when the keys are configured, else the host-relative /uploads/<key>.
// It converts to AVIF where ImageMagick is installed (img.ToAVIF).
func (s Store) Put(ctx context.Context, data []byte, prefix string) (string, error) {
	kind := img.Sniff(data)
	if kind == "" {
		return "", lux.Invalid("Only PNG, JPEG, GIF, WebP, BMP or AVIF images can be uploaded")
	}
	ext := img.Ext(kind)
	if avif := img.ToAVIF(ctx, data, kind); avif != nil {
		data, kind, ext = avif, "image/avif", ".avif"
	}
	sum := sha1.Sum(data)
	parts := []string{"hash", prefix, hex.EncodeToString(sum[:]) + ext}
	if s.Dev {
		parts = append([]string{"dev"}, parts...)
	}
	key := strings.Join(parts, "/")
	if !s.r2() {
		return s.storeLocal(key, data)
	}
	if err := s.put(ctx, key, kind, data); err != nil {
		return "", err
	}
	return strings.TrimRight(s.R2.PublicURL, "/") + "/" + key, nil
}

// objectKey is a key PutObject accepts: lowercase segments joined by "/", each of [a-z0-9._-]
// and never "." or "..".
var objectKey = regexp.MustCompile(`^[a-z0-9_-][a-z0-9._-]*(?:/[a-z0-9_-][a-z0-9._-]*)*$`)

// PutObject stores data of any type under key (<dev/> is prepended in development) and returns
// its public URL: on R2 when the keys are configured, else the host-relative /uploads/<key>.
// Unlike Put it does not look at the content: the caller names the key and the content type.
func (s Store) PutObject(ctx context.Context, key, contentType string, data []byte) (string, error) {
	if !objectKey.MatchString(key) || strings.Contains(key, "..") {
		return "", fmt.Errorf("cdn: bad object key %q", key)
	}
	if s.Dev {
		key = "dev/" + key
	}
	if !s.r2() {
		return s.storeLocal(key, data)
	}
	if err := s.put(ctx, key, contentType, data); err != nil {
		return "", err
	}
	return strings.TrimRight(s.R2.PublicURL, "/") + "/" + key, nil
}

// PutURL downloads a user-supplied image URL (fetch.Get) and stores it; a URL already on this
// store is returned as is.
func (s Store) PutURL(ctx context.Context, rawURL, prefix string, maxBytes int64) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if s.Own(rawURL) {
		return rawURL, nil
	}
	data, err := fetch.Get(ctx, rawURL, maxBytes)
	if err != nil {
		return "", lux.Invalid("Could not download the image: " + err.Error())
	}
	return s.Put(ctx, data, prefix)
}

// Local: u is a file Put wrote locally (served on every host); with R2 configured no local
// path counts.
func (s Store) Local(u string) bool {
	if s.r2() {
		return false
	}
	m := localPath.FindStringSubmatch(u)
	if m == nil {
		return false
	}
	prefix := s.Prefix
	if prefix == nil {
		prefix = defaultPrefix
	}
	return prefix.MatchString(m[1])
}

// Own: u is already on this store, on R2 or local.
func (s Store) Own(u string) bool {
	pub := s.R2.PublicURL
	return (pub != "" && strings.HasPrefix(u, strings.TrimRight(pub, "/")+"/")) || s.Local(u)
}

// Displayable: v may be stored as an image to show (avatar, logo): an http(s) URL or a local
// upload.
func (s Store) Displayable(v string) bool {
	return strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://") || s.Local(v)
}

// Sized is u at about width pixels where this store or u's host can size it (Ruby's
// Cdn.cdn_url), else "". Hosts match by parsed hostname, exact or a subdomain.
func (s Store) Sized(u string, width int) string {
	if s.Local(u) {
		return u
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return ""
	}
	host := strings.ToLower(p.Hostname())
	plain := p.Scheme + "://" + p.Host + p.EscapedPath()
	switch {
	case link.InDomains(host, []string{"ui-avatars.com", "dicebear.com"}):
		return u
	case s.Own(u):
		return u
	case link.InDomains(host, []string{"unsplash.com", "pexels.com", "imgix.net"}):
		return plain + "?w=" + strconv.Itoa(width)
	case host == "pbs.twimg.com":
		size := "small"
		if width > 1200 {
			size = "large"
		} else if width > 650 {
			size = "medium"
		}
		return plain + "?format=jpg&name=" + size
	case link.InDomains(host, []string{"live.staticflickr.com", "img.atlasobscura.com"}):
		return u
	}
	return ""
}

// Resized is Sized, else u through the Resizer proxy (Ruby's String#resized), so a foreign
// host (an SVG too, which the proxy rasterizes on its own origin) never sees the viewer.
// Without a Resizer it is u.
func (s Store) Resized(u string, width int) string {
	if sized := s.Sized(u, width); sized != "" {
		return sized
	}
	if s.Resizer == "" {
		return u
	}
	return fmt.Sprintf("%s/w%d?%s", s.Resizer, width, url.QueryEscape(strings.Replace(u, "https://", "", 1)))
}

func (s Store) r2() bool { return s.R2.Key != "" && s.R2.Secret != "" }

func (s Store) storeLocal(key string, data []byte) (string, error) {
	if s.Dir == "" {
		return "", errors.New("cdn: no R2 credentials and no static dir for local uploads")
	}
	file := filepath.Join(s.Dir, LocalDir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		return "", err
	}
	return "/" + LocalDir + "/" + key, nil
}

// put is an S3 PUT signed with AWS Signature V4 (region auto).
func (s Store) put(ctx context.Context, key, contentType string, body []byte) error {
	r2 := s.R2
	host := r2.Account + ".r2.cloudflarestorage.com"
	path := "/" + r2.Bucket + "/" + key
	now := time.Now().UTC()
	date, amzDate := now.Format("20060102"), now.Format("20060102T150405Z")
	bodySHA := sha256Hex(body)
	signed := "content-type;host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{
		http.MethodPut, path, "",
		"content-type:" + contentType, "host:" + host, "x-amz-content-sha256:" + bodySHA, "x-amz-date:" + amzDate, "",
		signed, bodySHA,
	}, "\n")
	scope := date + "/auto/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	k := hmacSHA256([]byte("AWS4"+r2.Secret), date)
	for _, part := range []string{"auto", "s3", "aws4_request"} {
		k = hmacSHA256(k, part)
	}
	signature := hex.EncodeToString(hmacSHA256(k, toSign))

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://"+host+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", bodySHA)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", r2.Key, scope, signed, signature))
	res, err := r2Client.Do(req)
	if err != nil {
		return fmt.Errorf("cdn: r2 put: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("cdn: r2 put %s: %d %s", key, res.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
