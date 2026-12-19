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

	endpoint string // test override of the R2 endpoint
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
	key, err := s.storeKey(key)
	if err != nil {
		return "", err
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

func (s Store) localFile(key string) (string, error) {
	if s.Dir == "" {
		return "", errors.New("cdn: no R2 credentials and no static dir for local uploads")
	}
	return filepath.Join(s.Dir, LocalDir, filepath.FromSlash(key)), nil
}

func (s Store) storeLocal(key string, data []byte) (string, error) {
	file, err := s.localFile(key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		return "", err
	}
	return "/" + LocalDir + "/" + key, nil
}

// base is the R2 endpoint, https://<account>.r2.cloudflarestorage.com (endpoint overrides it).
func (s Store) base() string {
	if s.endpoint != "" {
		return s.endpoint
	}
	return "https://" + s.R2.Account + ".r2.cloudflarestorage.com"
}

// signKey is the SigV4 signing key for date (YYYYMMDD), region auto, service s3.
func (s Store) signKey(date string) []byte {
	k := hmacSHA256([]byte("AWS4"+s.R2.Secret), date)
	for _, part := range []string{"auto", "s3", "aws4_request"} {
		k = hmacSHA256(k, part)
	}
	return k
}

// request is an S3 call signed with AWS Signature V4 (region auto) in the Authorization header.
// The caller closes the body; contentType is signed only when given.
func (s Store) request(ctx context.Context, method, key, contentType string, body []byte) (*http.Response, error) {
	base := s.base()
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	path := "/" + s.R2.Bucket + "/" + key
	now := time.Now().UTC()
	date, amzDate := now.Format("20060102"), now.Format("20060102T150405Z")
	bodySHA := sha256Hex(body)
	var canonHeaders, signed string
	if contentType != "" {
		canonHeaders, signed = "content-type:"+contentType+"\n", "content-type;"
	}
	canonHeaders += "host:" + u.Host + "\nx-amz-content-sha256:" + bodySHA + "\nx-amz-date:" + amzDate + "\n"
	signed += "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{method, path, "", canonHeaders, signed, bodySHA}, "\n")
	scope := date + "/auto/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	signature := hex.EncodeToString(hmacSHA256(s.signKey(date), toSign))

	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", bodySHA)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", s.R2.Key, scope, signed, signature))
	res, err := r2Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cdn: r2 %s: %w", strings.ToLower(method), err)
	}
	return res, nil
}

func failure(op, key string, res *http.Response) error {
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	return fmt.Errorf("cdn: r2 %s %s: %d %s", op, key, res.StatusCode, strings.TrimSpace(string(msg)))
}

func (s Store) put(ctx context.Context, key, contentType string, body []byte) error {
	res, err := s.request(ctx, http.MethodPut, key, contentType, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return failure("put", key, res)
	}
	return nil
}

// storeKey validates a caller key like PutObject does and adds the dev/ prefix.
func (s Store) storeKey(key string) (string, error) {
	if !objectKey.MatchString(key) || strings.Contains(key, "..") {
		return "", fmt.Errorf("cdn: bad object key %q", key)
	}
	if s.Dev {
		key = "dev/" + key
	}
	return key, nil
}

// PresignPut is a URL a client can PUT one object to directly (query-string SigV4, no bytes
// through the app), for a key PutObject accepts (<dev/> is prepended in development). The
// client must send the same Content-Type (signed when non-empty) and the bucket needs a CORS
// rule allowing PUT from the app origin. The caller picks the key, never derive it from user
// input. R2 keys are required; local storage has no equivalent.
func (s Store) PresignPut(key, contentType string, expires time.Duration) (string, error) {
	if !s.r2() {
		return "", errors.New("cdn: presign needs R2 credentials")
	}
	secs := int64(expires / time.Second)
	if secs < 1 || secs > 7*24*3600 {
		return "", fmt.Errorf("cdn: presign expiry %v out of range", expires)
	}
	key, err := s.storeKey(key)
	if err != nil {
		return "", err
	}
	base := s.base()
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	date, amzDate := now.Format("20060102"), now.Format("20060102T150405Z")
	scope := date + "/auto/s3/aws4_request"
	canonHeaders, signed := "host:"+u.Host+"\n", "host"
	if contentType != "" {
		canonHeaders, signed = "content-type:"+contentType+"\n"+canonHeaders, "content-type;host"
	}
	// Encode sorts by name and escapes the "/" of the credential, as the canonical request demands
	q := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {s.R2.Key + "/" + scope},
		"X-Amz-Date":          {amzDate},
		"X-Amz-Expires":       {strconv.FormatInt(secs, 10)},
		"X-Amz-SignedHeaders": {signed},
	}.Encode()
	path := "/" + s.R2.Bucket + "/" + key
	canonical := strings.Join([]string{http.MethodPut, path, q, canonHeaders, signed, "UNSIGNED-PAYLOAD"}, "\n")
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	return base + path + "?" + q + "&X-Amz-Signature=" + hex.EncodeToString(hmacSHA256(s.signKey(date), toSign)), nil
}

// Delete removes the object stored under key (as given to PutObject); a missing object is not
// an error. Locally it removes the file.
func (s Store) Delete(ctx context.Context, key string) error {
	key, err := s.storeKey(key)
	if err != nil {
		return err
	}
	if !s.r2() {
		file, err := s.localFile(key)
		if err != nil {
			return err
		}
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	res, err := s.request(ctx, http.MethodDelete, key, "", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 && res.StatusCode != http.StatusNotFound {
		return failure("delete", key, res)
	}
	return nil
}

// Head reports whether an object exists under key (as given to PutObject).
func (s Store) Head(ctx context.Context, key string) (bool, error) {
	key, err := s.storeKey(key)
	if err != nil {
		return false, err
	}
	if !s.r2() {
		file, err := s.localFile(key)
		if err != nil {
			return false, err
		}
		info, err := os.Stat(file)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.Mode().IsRegular(), err
	}
	res, err := s.request(ctx, http.MethodHead, key, "", nil)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode/100 == 2:
		return true, nil
	case res.StatusCode == http.StatusNotFound:
		return false, nil
	}
	return false, failure("head", key, res)
}

// ErrNotFound is what Get answers for a missing object.
var ErrNotFound = errors.New("cdn: object not found")

// Get reads the object stored under key (as given to PutObject), signed, so a prefix that is
// not publicly readable works; locally it reads the file. A missing object is ErrNotFound.
func (s Store) Get(ctx context.Context, key string) ([]byte, error) {
	key, err := s.storeKey(key)
	if err != nil {
		return nil, err
	}
	if !s.r2() {
		file, err := s.localFile(key)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return data, err
	}
	res, err := s.request(ctx, http.MethodGet, key, "", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode/100 == 2:
		return io.ReadAll(res.Body)
	case res.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	}
	return nil, failure("get", key, res)
}

// URL is the public address of key as PutObject stores it (<dev/> prepended in development): on
// R2 when the keys are configured, else the host-relative /uploads/<key>. KeyFor reverses it.
func (s Store) URL(key string) (string, error) {
	key, err := s.storeKey(key)
	if err != nil {
		return "", err
	}
	if s.r2() {
		return strings.TrimRight(s.R2.PublicURL, "/") + "/" + key, nil
	}
	return "/" + LocalDir + "/" + key, nil
}

// KeyFor is the key, as PutObject takes it, of a URL this store produced: its R2 public URL or
// its local /uploads/ path. Any other URL is false.
func (s Store) KeyFor(u string) (string, bool) {
	var key string
	if pub := strings.TrimRight(s.R2.PublicURL, "/"); s.r2() && pub != "" {
		if !strings.HasPrefix(u, pub+"/") {
			return "", false
		}
		key = u[len(pub)+1:]
	} else {
		if !strings.HasPrefix(u, "/"+LocalDir+"/") {
			return "", false
		}
		key = u[len(LocalDir)+2:]
	}
	if s.Dev {
		var ok bool
		if key, ok = strings.CutPrefix(key, "dev/"); !ok {
			return "", false
		}
	}
	if !objectKey.MatchString(key) || strings.Contains(key, "..") {
		return "", false
	}
	return key, true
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
