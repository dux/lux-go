package luxtest

import (
	"testing"

	"github.com/dux/lux-go/lux/locale"
)

// CheckLocales fails t unless every translation file in dir parses and every language of a
// topic ships the same keys (locale.Check): an app's test of config/locales.
func CheckLocales(t *testing.T, dir string) {
	t.Helper()
	if err := locale.Check(dir); err != nil {
		t.Error(err)
	}
}
