package code

import (
	"testing"

	"github.com/dux/lux-go/lux/luxtest"
)

// every language of a topic in config/locales ships the same keys
func TestLocales(t *testing.T) {
	luxtest.CheckLocales(t, "../../config/locales", "en", "hr")
}
