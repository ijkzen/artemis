package ui

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The attention notifier. A live attention intent — an approval, a finished
// execution, a lost connection — is a signal that the user is needed; the
// shell maps each new intent to one notification whose body names the kind
// alone, never conversation content, and whose click opens the app and
// routes to the session. The tray mirrors what still waits.

// Notifier posts one notification. The desktop renders the ID — which a
// click routes back through — and the body, which names the kind alone;
// click is what the notification's click does. The injected hook wins, and
// the platform's notifications follow.
type Notifier func(id, title, body string, click func())

// notifyIDField is the separator of a notification ID's fields. The ID
// carries the intent's server, session, and kind, so a click — even of a
// notification from an earlier run — routes to what it was about.
const notifyIDField = "|"

// notifyKey identifies one posted notification's intent.
type notifyKey struct {
	server  string
	session string
	kind    clientcore.AttentionKind
}

// watchAttention posts a notification for every new attention intent the
// core fires, and forgets one when its intent is gone. It runs until the
// app quits, like the core's own repaint loop; the stop it returns ends it
// early, which tests and hosts use.
func (d *Desktop) watchAttention() (stop func()) {
	signals, cancel := d.core.Subscribe()
	stopCh := make(chan struct{})
	go func() {
		defer cancel()
		d.mu.Lock()
		posted := map[notifyKey]bool{}
		d.mu.Unlock()
		for {
			select {
			case <-signals:
			case <-stopCh:
				return
			}
			d.mu.Lock()
			// A shell with an injected notifier — a test or a host — posts
			// without a window; the platform path needs the app up.
			enabled := d.prefs.Notifications && (d.win != nil || d.cfg.Notify != nil)
			d.mu.Unlock()
			intents := d.core.Attention()
			live := map[notifyKey]bool{}
			for _, intent := range intents {
				key := notifyKey{intent.Server, string(intent.Session), intent.Kind}
				live[key] = true
				d.mu.Lock()
				seen := posted[key]
				d.mu.Unlock()
				if seen || !enabled {
					continue
				}
				d.mu.Lock()
				posted[key] = true
				d.mu.Unlock()
				d.notify(intent)
			}
			for key := range posted {
				if !live[key] {
					delete(posted, key)
				}
			}
			// The tray mirrors what still waits, click-only: the count in
			// its title, nothing of the content anywhere.
			d.setTrayWaiting(len(intents))
		}
	}()
	return func() { close(stopCh) }
}

// notify posts one notification for an intent. The body names the kind; the
// click shows the app and focuses the intent's session.
func (d *Desktop) notify(intent clientcore.AttentionIntent) {
	notifier := d.notifier()
	if notifier == nil {
		return
	}
	notifier(notificationID(intent), "Artemis", notifyBody(intent.Kind), func() {
		d.routeNotification(intent)
	})
}

// routeNotification is a notification click's landing: the app shows, and
// the intent's server and session open.
func (d *Desktop) routeNotification(intent clientcore.AttentionIntent) {
	d.showWindow()
	if intent.Session == "" {
		return
	}
	d.mu.Lock()
	d.activeServerID = intent.Server
	d.mu.Unlock()
	d.selectSession(string(intent.Session))
}

// windowFocusChanged reports the window's focus to the core and, when the
// window gains it, drops the open session's waiting intents: the user is
// here, and the session on screen is the one they are looking at.
func (d *Desktop) windowFocusChanged(focused bool) {
	d.core.SetForeground(focused)
}

// notifier is the notification hook: the injected one, or the platform's.
func (d *Desktop) notifier() Notifier {
	if d.cfg.Notify != nil {
		return d.cfg.Notify
	}
	return platformNotifier
}

// notificationID names one intent's notification, so a second intent of the
// same key replaces the first instead of stacking, and a click routes.
func notificationID(intent clientcore.AttentionIntent) string {
	return "artemis" + notifyIDField + intent.Server + notifyIDField +
		string(intent.Session) + notifyIDField + string(intent.Kind)
}

// intentOfID reads a notification ID's intent back. A foreign ID routes to
// nothing.
func intentOfID(id string) (clientcore.AttentionIntent, bool) {
	if !strings.HasPrefix(id, "artemis"+notifyIDField) {
		return clientcore.AttentionIntent{}, false
	}
	fields := strings.SplitN(strings.TrimPrefix(id, "artemis"+notifyIDField), notifyIDField, 3)
	if len(fields) != 3 {
		return clientcore.AttentionIntent{}, false
	}
	return clientcore.AttentionIntent{
		Server:  fields[0],
		Session: clientcore.ID(fields[1]),
		Kind:    clientcore.AttentionKind(fields[2]),
	}, true
}

// notifyLogPath holds the notification failures' log file, set once at
// start. Empty means stderr alone carries it (the tests' case).
var notifyLogPath string

// logNotificationFailure records a Show that did not deliver: slog puts it
// on stderr, and the file beside the prefs keeps it for a bundled run,
// whose stderr nobody sees.
func logNotificationFailure(id string, err error) {
	slog.Error("the notification was not shown", "id", id, "err", err)
	if notifyLogPath == "" {
		return
	}
	line := fmt.Sprintf("%s id=%s err=%v\n", time.Now().Format(time.RFC3339), id, err)
	if file, err := os.OpenFile(notifyLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.WriteString(line)
		_ = file.Close()
	}
}

// platformNotifier posts one notification. The click routes through the
// app's OnNotificationClick registration, which carries the ID; Show runs
// off the UI thread, so a main-thread callback never waits on the system.
// Its failure is logged, never swallowed: a denied or unsupported center
// would otherwise lose every banner without a trace.
var platformNotifier Notifier = func(id, title, body string, click func()) {
	_ = click
	notification := mygo.NewNotification(mygo.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
	})
	go func() {
		if err := notification.Show(); err != nil {
			logNotificationFailure(id, err)
		}
	}()
}

// notifyBody is a kind's body text in the language the app shows. It is the
// localized kind alone: a notification never carries conversation content.
func notifyBody(kind clientcore.AttentionKind) string {
	return msgNow("notify."+notifyBodyKey(kind), nil)
}

// notifyBodyKey is a kind's message key suffix.
func notifyBodyKey(kind clientcore.AttentionKind) string {
	switch kind {
	case clientcore.AttentionApproval:
		return "approval"
	case clientcore.AttentionExecutionFinished:
		return "finished"
	case clientcore.AttentionExecutionFailed:
		return "failed"
	case clientcore.AttentionExecutionInterrupted:
		return "interrupted"
	case clientcore.AttentionSubagentReturned:
		return "subagent"
	case clientcore.AttentionConnectionLost:
		return "connectionLost"
	case clientcore.AttentionConnectionRestored:
		return "connectionRestored"
	}
	return ""
}

// copyText puts one value on the clipboard: a pairing link, or the code
// beside it.
func copyText(text string) {
	_ = mygo.Clipboard.Write(transfer.New(transfer.NewItem(
		transfer.Bytes(transfer.Text, []byte(text)),
	)))
}
