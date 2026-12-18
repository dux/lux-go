package lux

import (
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the framework config. Apps embed it inline in their own config struct:
//
//	type AppConfig struct {
//		lux.Config `yaml:",inline"`
//		Stripe struct{ Key string `yaml:"key"` } `yaml:"stripe"`
//	}
type Config struct {
	full   any    // the whole struct LoadConfig filled (the app's), for bin/app lux config
	Env    string `yaml:"-"`      // development | production | test
	Host   string `yaml:"host"`   // public base URL, e.g. http://lvh.me:3000
	Listen string `yaml:"listen"` // env PORT overrides to "127.0.0.1:"+PORT
	Secret string `yaml:"secret"` // >= 32 bytes; env SECRET overrides
	Static string `yaml:"static"` // dir served at GET /; "" = off
	Views  string `yaml:"views"`  // dir for c.Render, relative to the working dir
	DB     struct {
		URL              string        `yaml:"url"` // env DB_URL overrides
		Migrate          bool          `yaml:"migrate"`
		MaxConns         int32         `yaml:"max_conns"`
		StatementTimeout time.Duration `yaml:"statement_timeout"` // sent to Postgres; 0 = none
	} `yaml:"db"`
	Cache struct {
		MaxMB  int           `yaml:"max_mb"` // lux's row cache, and the memory store
		TTL    time.Duration `yaml:"ttl"`    // export entry TTL
		Store  string        `yaml:"store"`  // app cache: memory | dir | redis
		Dir    string        `yaml:"dir"`    // the dir store's directory
		Redis  string        `yaml:"redis"`  // the redis store's URL
		Prefix string        `yaml:"prefix"` // the redis store's key prefix
	} `yaml:"cache"`
	Auth struct {
		Realm        string        `yaml:"realm"` // AuthCog host (https) or base URL, e.g. http://auth.lvh.me:3000
		Path         string        `yaml:"path"`  // the sign-in route; "" = none
		Hosts        []string      `yaml:"hosts"` // exact trusted hosts; empty = hostname of Host and its subdomains
		Cookie       string        `yaml:"cookie"`
		CookieDomain string        `yaml:"cookie_domain"` // session cookie Domain; "" = the request host only
		SessionTTL   time.Duration `yaml:"session_ttl"`
	} `yaml:"auth"`
	API struct {
		Docs bool `yaml:"docs"` // false -> GET /api and /api/openapi.json are 404
	} `yaml:"api"`
	Locale struct {
		Default   string   `yaml:"default"`
		Available []string `yaml:"available"` // URL prefixes /<lang>; empty = no detection
		Dir       string   `yaml:"dir"`       // <dir>/<topic>/<lang>.txt or .yaml
		Client    []string `yaml:"client"`    // topics served at /_lux_/locale; empty = none
	} `yaml:"locale"`
	Mail struct {
		From string `yaml:"from"` // "AuthCog <bot@authcog.com>"
		SMTP struct {
			Host     string `yaml:"host"` // "" = write ./tmp/mail/*.html
			Port     int    `yaml:"port"`
			User     string `yaml:"user"`
			Password string `yaml:"password"`
		} `yaml:"smtp"`
	} `yaml:"mail"`
	// ExceptionsLog gets one JSON line per 500 in dboss's exceptions format; "" = off
	ExceptionsLog string `yaml:"exceptions_log"`
	// AdminEmails are the users c.Admin is true for, matched case-insensitively: they may open
	// the job viewer
	AdminEmails []string `yaml:"admin_emails"`
	Jobs        struct {
		Path      string         `yaml:"path"`      // the job viewer; "" = none
		Subdomain string         `yaml:"subdomain"` // the viewer answers only on <subdomain>.<host>; "" = every host
		Log       string         `yaml:"log"`       // the job log; "" = off
		Queues    map[string]int `yaml:"queues"`    // queue name -> jobs it runs at once (JobOpts.Queue)
	} `yaml:"jobs"`
}

// defaultConfig is merged under the file's default section, so an explicit ~ clears a default.
const defaultConfig = `
listen: 127.0.0.1:3000
views: views
exceptions_log: log/app.exceptions.log
db:
  migrate: true
  max_conns: 10
  statement_timeout: 30s
cache:
  max_mb: 50
  ttl: 1h
  store: memory
  dir: tmp/app-cache
  redis: redis://localhost:6379/0
auth:
  realm: auth.authcog.com
  path: /authcog
  cookie: lux_session
  session_ttl: 720h
api:
  docs: true
locale:
  default: en
  dir: config/locales
mail:
  smtp:
    port: 587
jobs:
  path: /lux/jobs
  log: log/lux_job.log
  queues:
    default: 1
    mail: 4
`

func (c *Config) luxConfig() *Config { return c }

// Dev is true in development and test.
func (c *Config) Dev() bool { return c.Env != "production" }

var envNames = []string{"development", "production", "test"}

// ReadDotEnv parses ./.env, then ./.env.local (which wins): KEY=value lines, blank lines and
// # comments skipped, an "export " prefix and surrounding quotes dropped. Missing files are fine.
func ReadDotEnv() (map[string]string, error) {
	vars := map[string]string{}
	for _, path := range []string{".env", ".env.local"} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(raw)) {
			line = strings.TrimSpace(line)
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
			vars[key] = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return vars, nil
}

// LoadDotEnv sets the ReadDotEnv vars the environment does not set already, so the real
// environment wins over .env.local, which wins over .env. Call it before LoadConfig.
func LoadDotEnv() error {
	vars, err := ReadDotEnv()
	if err != nil {
		return err
	}
	for key, value := range vars {
		if _, set := os.LookupEnv(key); !set {
			os.Setenv(key, value)
		}
	}
	return nil
}

// LoadConfig reads the YAML file at path into target: the default section, deep-merged with the
// section named by LUX_ENV (maps merge per key, other values replace, ~ clears), then env
// overrides HOST, PORT, SECRET and DB_URL.
func LoadConfig(target interface{ luxConfig() *Config }, path string) error {
	env := os.Getenv("LUX_ENV")
	if env == "" {
		env = "development"
	}
	if !contains(envNames, env) {
		return fmt.Errorf("LUX_ENV must be development, production or test, got %q", env)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var root *yaml.Node
	if len(doc.Content) == 1 {
		root = doc.Content[0]
	}
	if root == nil || root.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: root must have a \"default\" mapping", path)
	}
	var section, envSection *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		switch {
		case key.Value == "default":
			section = val
		case key.Value == env:
			envSection = val
		case !contains(envNames, key.Value):
			return fmt.Errorf("%s:%d: unknown section %q (sections: default, development, production, test)", path, key.Line, key.Value)
		}
	}
	if section == nil || section.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: root must have a \"default\" mapping", path)
	}

	var merged yaml.Node
	if err := yaml.Unmarshal([]byte(defaultConfig), &merged); err != nil {
		panic(err)
	}
	base := merged.Content[0]
	mergeNode(base, section)
	if envSection != nil && envSection.Tag != "!!null" {
		if envSection.Kind != yaml.MappingNode {
			return fmt.Errorf("%s:%d: section %q must be a mapping", path, envSection.Line, env)
		}
		mergeNode(base, envSection)
	}
	if err := checkKeys(base, reflect.TypeOf(target).Elem()); err != nil {
		return fmt.Errorf("%s:%w", path, err)
	}

	cfg := target.luxConfig()
	*cfg = Config{}
	if err := base.Decode(target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	cfg.Env, cfg.full = env, target
	if v := os.Getenv("HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("PORT"); v != "" {
		cfg.Listen = "127.0.0.1:" + v
	}
	if v := os.Getenv("SECRET"); v != "" {
		cfg.Secret = v
	}
	if v := os.Getenv("DB_URL"); v != "" {
		cfg.DB.URL = v
	}
	return cfg.check()
}

func (c *Config) check() error {
	var errs []error
	if c.Host == "" {
		errs = append(errs, errors.New("config: host is required"))
	} else if u, err := url.Parse(c.Host); err != nil || u.Scheme == "" || u.Host == "" {
		errs = append(errs, fmt.Errorf("config: host must be a URL like http://lvh.me:3000, got %q", c.Host))
	}
	if c.Secret == "" {
		errs = append(errs, errors.New("config: secret is required (or set SECRET)"))
	} else if len(c.Secret) < 32 {
		errs = append(errs, errors.New("config: secret must be at least 32 bytes"))
	}
	if c.DB.URL == "" {
		errs = append(errs, errors.New("config: db.url is required (or set DB_URL)"))
	}
	if c.Cache.MaxMB < 1 {
		errs = append(errs, errors.New("config: cache.max_mb must be at least 1"))
	}
	switch c.Cache.Store {
	case "", "memory":
	case "dir":
		if c.Cache.Dir == "" {
			errs = append(errs, errors.New("config: cache.dir is required with cache.store dir"))
		}
	case "redis":
		if c.Cache.Redis == "" || c.Cache.Prefix == "" {
			errs = append(errs, errors.New("config: cache.redis and cache.prefix (the app's key prefix, e.g. \"myapp:\") are required with cache.store redis"))
		}
	default:
		errs = append(errs, fmt.Errorf("config: cache.store must be memory, dir or redis, got %q", c.Cache.Store))
	}
	if len(c.Locale.Available) > 0 && !contains(c.Locale.Available, c.Locale.Default) {
		errs = append(errs, fmt.Errorf("config: locale.default %q must be one of locale.available", c.Locale.Default))
	}
	if c.Mail.From != "" {
		if _, err := mail.ParseAddress(c.Mail.From); err != nil {
			errs = append(errs, fmt.Errorf("config: mail.from %q: %v", c.Mail.From, err))
		}
	} else if c.Mail.SMTP.Host != "" {
		errs = append(errs, errors.New("config: mail.from is required with mail.smtp.host"))
	}
	if p := c.Jobs.Path; p != "" && (!strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/")) {
		errs = append(errs, fmt.Errorf("config: jobs.path must start with / and not end with one, got %q", p))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Jobs.Queues)) {
		if n := c.Jobs.Queues[name]; n < 1 {
			errs = append(errs, fmt.Errorf("config: jobs.queues.%s must be at least 1, got %d", name, n))
		}
	}
	return errors.Join(errs...)
}

// mergeNode merges mapping over into mapping base: nested mappings per key, a null value deletes
// the key, anything else replaces.
func mergeNode(base, over *yaml.Node) {
	for i := 0; i < len(over.Content); i += 2 {
		key, val := over.Content[i], over.Content[i+1]
		at := -1
		for j := 0; j < len(base.Content); j += 2 {
			if base.Content[j].Value == key.Value {
				at = j
				break
			}
		}
		switch {
		case val.Tag == "!!null":
			if at >= 0 {
				base.Content = append(base.Content[:at], base.Content[at+2:]...)
			}
		case at < 0:
			base.Content = append(base.Content, key, val)
		case val.Kind == yaml.MappingNode && base.Content[at+1].Kind == yaml.MappingNode:
			mergeNode(base.Content[at+1], val)
		default:
			base.Content[at], base.Content[at+1] = key, val
		}
	}
}

// checkKeys refuses the first mapping key that no field of t takes. The error starts with the
// line number (the caller prefixes the path).
func checkKeys(node *yaml.Node, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Struct && node.Kind == yaml.MappingNode:
		fields := map[string]reflect.Type{}
		yamlFields(t, fields)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			ft, ok := fields[key.Value]
			if !ok {
				msg := fmt.Sprintf("%d: unknown key %q", key.Line, key.Value)
				if hint := closest(key.Value, fields); hint != "" {
					msg += fmt.Sprintf(" (did you mean %q?)", hint)
				}
				return errors.New(msg)
			}
			if err := checkKeys(node.Content[i+1], ft); err != nil {
				return err
			}
		}
	case t.Kind() == reflect.Slice && node.Kind == yaml.SequenceNode:
		for _, item := range node.Content {
			if err := checkKeys(item, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

func yamlFields(t reflect.Type, out map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if strings.Contains(","+opts+",", ",inline,") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				yamlFields(ft, out)
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		out[name] = f.Type
	}
}

func closest(key string, fields map[string]reflect.Type) string {
	best, bestDist := "", 3
	for name := range fields {
		if d := levenshtein(key, name); d < bestDist || (d == bestDist && name < best) {
			best, bestDist = name, d
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
