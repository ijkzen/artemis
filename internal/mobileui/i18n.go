package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
)

// msg says one message of the shared catalog in the language the context
// shows. The desktop shell reads the same catalog, so both clients say the
// same thing in the same words.
func msg(c *ui.Context, key string, args map[string]any) string {
	return clienttext.Msg(c, key, args)
}

// msgNow says one message in the language the app shows, off the UI thread.
func msgNow(key string, args map[string]any) string {
	return clienttext.MsgNow(key, args)
}
