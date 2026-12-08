package ui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
)

// msg says one message of the shared catalog in the language the context
// shows. A missing key says the key itself, which a review of the running app
// shows at once.
func msg(c *ui.Context, key string, args map[string]any) string {
	return clienttext.Msg(c, key, args)
}

// msgNow says one message in the language the app shows, off the UI thread:
// notifications and tray titles have no context.
func msgNow(key string, args map[string]any) string {
	return clienttext.MsgNow(key, args)
}
