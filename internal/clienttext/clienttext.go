// Package clienttext is the message catalog the desktop and mobile clients
// share. One catalog keeps both shells saying the same thing in the same
// words, and keeps a missing translation a single-file fix.
package clienttext

import (
	"embed"
	"io/fs"
	"log"
	"strings"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
)

//go:embed locales
var localesFS embed.FS

// catalog is the shared catalog. A failure to read the embedded files is a
// build defect, not a runtime condition.
var catalog *i18n.Catalog

func init() {
	dir, err := fs.Sub(localesFS, "locales")
	if err != nil {
		log.Printf("clienttext: read the locales: %v", err)
		return
	}
	loaded, err := i18n.NewCatalog(dir, "en")
	if err != nil {
		log.Printf("clienttext: load the message catalog: %v", err)
		return
	}
	i18n.Register(loaded)
	catalog = loaded
}

// Msg says one message of the catalog in the language the context shows. A
// missing key says the key itself, which a review of the running app shows at
// once.
func Msg(c *ui.Context, key string, args map[string]any) string {
	if catalog == nil {
		return key
	}
	return catalog.Format(c.Locale(), key, args)
}

// MsgNow says one message in the language the app shows, off the UI thread:
// notifications and tray titles have no context.
func MsgNow(key string, args map[string]any) string {
	if catalog == nil {
		return key
	}
	return catalog.Format(i18n.Locale(), key, args)
}

// Languages lists the catalog's written languages.
func Languages() []string {
	if catalog == nil {
		return nil
	}
	return catalog.Languages()
}

// modelLevelKeys names the reasoning levels the catalog recommends, and the
// aliases providers use for the same level. A level outside the table keeps
// the provider's own ID.
var modelLevelKeys = map[string]string{
	"disabled":   "composer.model.level.off",
	"false":      "composer.model.level.off",
	"no":         "composer.model.level.off",
	"none":       "composer.model.level.off",
	"nothink":    "composer.model.level.off",
	"no-think":   "composer.model.level.off",
	"no_think":   "composer.model.level.off",
	"off":        "composer.model.level.off",
	"minimal":    "composer.model.level.minimal",
	"low":        "composer.model.level.low",
	"medium":     "composer.model.level.medium",
	"high":       "composer.model.level.high",
	"extra-high": "composer.model.level.xhigh",
	"extra_high": "composer.model.level.xhigh",
	"xhigh":      "composer.model.level.xhigh",
	"max":        "composer.model.level.max",
	"ultra":      "composer.model.level.ultra",
}

// ModelLevelLabel names a reasoning level in the context's language. A level
// the shared table does not know is the provider's own name and shows as is.
func ModelLevelLabel(c *ui.Context, level string) string {
	key, ok := modelLevelKeys[strings.ToLower(strings.TrimSpace(level))]
	if !ok {
		return level
	}
	return Msg(c, key, nil)
}

// localeFiles returns the embedded locale directory, for the catalog's own
// tests.
func localeFiles() fs.FS {
	dir, err := fs.Sub(localesFS, "locales")
	if err != nil {
		panic("clienttext: read the embedded locales: " + err.Error())
	}
	return dir
}
