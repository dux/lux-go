package lux

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const baseYAML = `
default:
  host: http://lvh.me:3000
  secret: 0123456789abcdef0123456789abcdef
  db:
    url: postgres:///dev
    max_conns: 4
  auth:
    hosts: [a.test, b.test]
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadTest(t *testing.T, env, body string) (*Config, error) {
	t.Helper()
	t.Setenv("LUX_ENV", env)
	t.Setenv("HOST", "")
	t.Setenv("PORT", "")
	t.Setenv("SECRET", "")
	t.Setenv("DB_URL", "")
	var cfg Config
	err := LoadConfig(&cfg, writeConfig(t, body))
	return &cfg, err
}

func TestLoadDotEnv(t *testing.T) {
	t.Chdir(t.TempDir())
	write := func(name, body string) {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "# comment\n\nLUXT_A=env\nLUXT_B=env\nLUXT_C=env\nexport LUXT_D='quoted'\n")
	write(".env.local", "LUXT_B=local\nLUXT_C=local\n")
	t.Setenv("LUXT_C", "shell")
	for _, k := range []string{"LUXT_A", "LUXT_B", "LUXT_D"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	if err := LoadDotEnv(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"LUXT_A": "env", "LUXT_B": "local", "LUXT_C": "shell", "LUXT_D": "quoted"}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestLoadConfigMerge(t *testing.T) {
	cfg, err := loadTest(t, "production", baseYAML+`
production:
  host: https://example.com
  db:
    url: postgres:///prod
  auth:
    hosts: [c.test]
    realm: ~
    path: ~
    cookie_domain: example.com
  cache:
    ttl: ~
development:
  host: http://ignored
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		got, want any
	}{
		{"env", cfg.Env, "production"},
		{"host replaced", cfg.Host, "https://example.com"},
		{"nested key replaced", cfg.DB.URL, "postgres:///prod"},
		{"sibling kept", cfg.DB.MaxConns, int32(4)},
		{"array replaced", cfg.Auth.Hosts, []string{"c.test"}},
		{"~ clears default string", cfg.Auth.Realm, ""},
		{"~ turns the sign-in route off", cfg.Auth.Path, ""},
		{"cookie_domain", cfg.Auth.CookieDomain, "example.com"},
		{"~ clears default duration", cfg.Cache.TTL, time.Duration(0)},
		{"default kept", cfg.Cache.MaxMB, 50},
		{"default kept", cfg.Auth.SessionTTL, 720 * time.Hour},
		{"default kept", cfg.Listen, "127.0.0.1:3000"},
		{"default kept", cfg.DB.Migrate, true},
		{"default kept", cfg.API.Docs, true},
		{"Dev", cfg.Dev(), false},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadTest(t, "", baseYAML)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "development" || !cfg.Dev() || cfg.Cache.MaxMB != 50 || cfg.Cache.TTL != time.Hour ||
		cfg.Auth.Path != "/authcog" || cfg.Auth.Cookie != "lux_session" || cfg.Auth.Realm != "auth.authcog.com" {
		t.Errorf("defaults: %+v", cfg)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	for _, tc := range []struct {
		name, env, body, want string
	}{
		{"unknown key with hint", "test", baseYAML + "  cahce:\n    max_mb: 1\n", `:10: unknown key "cahce" (did you mean "cache"?)`},
		{"nested unknown key", "test", baseYAML + "  db:\n    ulr: x\n", `:11: unknown key "ulr" (did you mean "url"?)`},
		{"unknown key no hint", "test", baseYAML + "  zzzzzz: 1\n", `:10: unknown key "zzzzzz"`},
		{"unknown key in env section", "test", baseYAML + "test:\n  listn: x\n", `:11: unknown key "listn" (did you mean "listen"?)`},
		{"invalid env", "staging", baseYAML, `LUX_ENV must be development, production or test, got "staging"`},
		{"no default", "test", "test:\n  host: x\n", `root must have a "default" mapping`},
		{"unknown section", "test", baseYAML + "staging:\n  host: x\n", `:10: unknown section "staging"`},
		{"missing secret", "test", strings.Replace(baseYAML, "  secret: 0123456789abcdef0123456789abcdef\n", "", 1), "secret is required"},
		{"short secret", "test", strings.Replace(baseYAML, "0123456789abcdef0123456789abcdef", "short", 1), "secret must be at least 32 bytes"},
		{"bad host", "test", strings.Replace(baseYAML, "http://lvh.me:3000", "lvh.me", 1), "host must be a URL"},
		{"missing db url", "test", strings.Replace(baseYAML, "    url: postgres:///dev\n", "", 1), "db.url is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadTest(t, tc.env, tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestLoadConfigEnvOverrides(t *testing.T) {
	t.Setenv("LUX_ENV", "test")
	t.Setenv("HOST", "http://lvh.me:3104")
	t.Setenv("SECRET", "from-env-from-env-from-env-from-env!")
	t.Setenv("PORT", "4000")
	t.Setenv("DB_URL", "postgres:///env")
	var cfg Config
	if err := LoadConfig(&cfg, writeConfig(t, baseYAML)); err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "http://lvh.me:3104" || cfg.Secret != "from-env-from-env-from-env-from-env!" || cfg.Listen != "127.0.0.1:4000" || cfg.DB.URL != "postgres:///env" {
		t.Errorf("overrides: %+v", cfg)
	}
}

type appConfig struct {
	Config `yaml:",inline"`
	Stripe struct {
		Key string `yaml:"key"`
	} `yaml:"stripe"`
}

func TestLoadConfigAppStruct(t *testing.T) {
	t.Setenv("LUX_ENV", "test")
	t.Setenv("SECRET", "")
	var cfg appConfig
	err := LoadConfig(&cfg, writeConfig(t, baseYAML+"  stripe:\n    key: sk_test\ntest:\n  stripe:\n    kye: x\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown key "kye" (did you mean "key"?)`) {
		t.Fatalf("err = %v", err)
	}
	if err := LoadConfig(&cfg, writeConfig(t, baseYAML+"  stripe:\n    key: sk_test\n")); err != nil {
		t.Fatal(err)
	}
	if cfg.Stripe.Key != "sk_test" || cfg.Host != "http://lvh.me:3000" || cfg.Cache.MaxMB != 50 {
		t.Errorf("app config: %+v", cfg)
	}
}

func TestLoadConfigCacheAndTimeout(t *testing.T) {
	cfg, err := loadTest(t, "test", baseYAML)
	if err != nil || cfg.DB.StatementTimeout != 30*time.Second {
		t.Errorf("statement_timeout = %v, %v", cfg.DB.StatementTimeout, err)
	}
	if _, err := loadTest(t, "test", baseYAML+"  cache:\n    max_mb: 0\n"); err == nil || !strings.Contains(err.Error(), "cache.max_mb must be at least 1") {
		t.Errorf("max_mb 0 err = %v", err)
	}
}
