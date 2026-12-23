package mobileui

import (
	"strings"

	"github.com/egoist/mygo"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Local notifications on touch mirror the desktop attention model: while
// notifications are enabled the app keeps its connections open when it
// leaves the foreground (for as long as the OS keeps the process alive),
// marks the core non-foreground so background intents fire, and posts one
// system notification per live intent with no conversation content. Tapping
// a notification opens its server and session. Notifications carry the kind
// alone, never conversation text.

const mobileNotifyIDPrefix = "artemis|"

// Notifier posts one notification. The ID encodes its intent for click
// routing; tests inject a recorder through MobileConfig.Notify.
type Notifier func(id, title, body string, click func())

func (m *Mobile) notificationsEnabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prefs.Notifications
}

func (m *Mobile) setNotifications(on bool) {
	m.mu.Lock()
	m.prefs.Notifications = on
	prefs := m.prefs
	m.mu.Unlock()
	go savePrefs(m.prefsPath, prefs)
}

func (m *Mobile) startAttentionWatcher() {
	if m.notifyStop != nil || (m.cfg.Notify == nil && !m.appRunning) {
		return
	}
	signals, cancel := m.core.Subscribe()
	stopCh := make(chan struct{})
	m.notifyStop = func() { close(stopCh) }
	go func() {
		defer cancel()
		posted := map[string]bool{}
		for {
			select {
			case _, ok := <-signals:
				if !ok {
					return
				}
			case <-stopCh:
				return
			}
			if !m.notificationsEnabled() || (m.cfg.Notify == nil && !m.appRunning) {
				continue
			}
			intents := m.core.Attention()
			live := map[string]bool{}
			for _, intent := range intents {
				key := string(intent.Kind) + "|" + intent.Server + "|" + string(intent.Session)
				live[key] = true
				if posted[key] {
					continue
				}
				posted[key] = true
				m.notifyAttention(intent)
			}
			for key := range posted {
				if !live[key] {
					delete(posted, key)
				}
			}
		}
	}()
}

func (m *Mobile) notifyAttention(intent clientcore.AttentionIntent) {
	notifier := m.cfg.Notify
	if notifier == nil {
		notifier = mobilePlatformNotifier
	}
	notifier(mobileNotificationID(intent), "Artemis", mobileNotifyBody(intent.Kind), func() {
		m.routeNotification(intent)
	})
}

var mobilePlatformNotifier Notifier = func(id, title, body string, click func()) {
	_ = click
	n := mygo.NewNotification(mygo.NotificationOptions{ID: id, Title: title, Body: body})
	go func() {
		if err := n.Show(); err != nil {
			logf("show the notification: %v", err)
		}
	}()
}

func mobileNotificationID(intent clientcore.AttentionIntent) string {
	return mobileNotifyIDPrefix + intent.Server + "|" + string(intent.Session) + "|" + string(intent.Kind)
}

func mobileIntentOfNotificationID(id string) (clientcore.AttentionIntent, bool) {
	rest, ok := strings.CutPrefix(id, mobileNotifyIDPrefix)
	if !ok {
		return clientcore.AttentionIntent{}, false
	}
	fields := strings.SplitN(rest, "|", 3)
	if len(fields) != 3 {
		return clientcore.AttentionIntent{}, false
	}
	return clientcore.AttentionIntent{
		Server:  fields[0],
		Session: clientcore.ID(fields[1]),
		Kind:    clientcore.AttentionKind(fields[2]),
	}, true
}

func mobileNotifyBody(kind clientcore.AttentionKind) string {
	return msgNow("notify."+mobileNotifyBodyKey(kind), nil)
}

func mobileNotifyBodyKey(kind clientcore.AttentionKind) string {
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

// routeNotification lands a notification click on its server and session,
// or on the server's workspace list for connection-scoped intents.
func (m *Mobile) routeNotification(intent clientcore.AttentionIntent) {
	if m.win != nil {
		m.win.Show()
	}
	if intent.Server == "" {
		return
	}
	if m.activeServerIDString() != intent.Server {
		if _, err := m.core.Server(intent.Server); err != nil {
			return
		}
		m.selectServer(intent.Server)
	}
	if intent.Session == "" {
		m.setTab(0)
		return
	}
	m.core.MarkAttentionSeen(intent.Server, intent.Session)
	if ws, ok := m.workspaceForSession(intent.Session); ok {
		m.selectSession(ws, string(intent.Session))
		return
	}
	// Summaries may still be syncing after a cold start: remember the target
	// and complete the landing from the view once the summary arrives.
	m.mu.Lock()
	m.pendingNotifyServer = intent.Server
	m.pendingNotifySession = string(intent.Session)
	m.mu.Unlock()
}

func (m *Mobile) activeServerIDString() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeServerID
}

func (m *Mobile) workspaceForSession(sessionID clientcore.ID) (string, bool) {
	server, _, ok := m.activeServer()
	if !ok {
		return "", false
	}
	for _, summary := range server.Summaries() {
		if summary.ID == sessionID {
			return string(summary.WorkspaceID), true
		}
	}
	return "", false
}

func (m *Mobile) flushPendingNotificationRoute() {
	m.mu.Lock()
	serverID := m.pendingNotifyServer
	sessionID := m.pendingNotifySession
	m.mu.Unlock()
	if serverID == "" || sessionID == "" {
		return
	}
	if ws, ok := m.workspaceForSession(clientcore.ParseID(sessionID)); ok {
		m.mu.Lock()
		m.pendingNotifyServer = ""
		m.pendingNotifySession = ""
		m.mu.Unlock()
		m.selectSession(ws, sessionID)
	}
}
