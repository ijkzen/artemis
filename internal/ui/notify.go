package ui

import (
	"strings"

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

// platformNotifier posts one notification. The click routes through the
// app's OnNotificationClick registration, which carries the ID; Show runs
// off the UI thread, so a main-thread callback never waits on the system.
var platformNotifier Notifier = func(id, title, body string, click func()) {
	_ = click
	notification := mygo.NewNotification(mygo.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
	})
	go func() {
		_ = notification.Show()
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

// copyPairLink puts the pairing link on the clipboard.
func copyPairLink(link string) {
	_ = mygo.Clipboard.Write(transfer.New(transfer.NewItem(
		transfer.Bytes(transfer.Text, []byte(link)),
	)))
}
