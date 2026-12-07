package ui

import (
	"embed"
	"io/fs"
	"log"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
)

// The app's messages: one catalog in English and Simplified Chinese, of ICU
// MessageFormat texts whose plural forms follow the language the app shows.
// Registering the catalog makes its languages the app's written languages,
// so the locale menu's System resolves between them for the user.

//go:embed locales
var localesFS embed.FS

// messages is the app's catalog. Init fills it; a failure to read the
// embedded files is a build defect, not a runtime condition.
var messages *i18n.Catalog

func init() {
	dir, err := fs.Sub(localesFS, "locales")
	if err != nil {
		log.Printf("ui: read the locales: %v", err)
		return
	}
	catalog, err := i18n.NewCatalog(dir, "en")
	if err != nil {
		log.Printf("ui: load the message catalog: %v", err)
		return
	}
	i18n.Register(catalog)
	messages = catalog
}

// msg says one message of the app's catalog in the language the context
// shows. A missing key says the key itself, which a review of the running
// app shows at once.
func msg(c *ui.Context, key string, args map[string]any) string {
	if messages == nil {
		return key
	}
	return messages.Format(c.Locale(), key, args)
}

// msgNow says one message of the app's catalog in the language the app
// shows, off the UI thread: notifications and tray titles have no context.
func msgNow(key string, args map[string]any) string {
	if messages == nil {
		return key
	}
	return messages.Format(i18n.Locale(), key, args)
}
