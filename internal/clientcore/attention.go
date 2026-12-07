package clientcore

import (
	"github.com/ijkzen/artemis/protocol"
)

// AttentionKind is the localized event type an attention intent carries. It
// is the only content an intent holds: no message text, no commands, no
// paths, no output. The client UI maps it to a localized string; a click
// routes to the intent's server, session, and request.
type AttentionKind string

const (
	// AttentionApproval reports a permission or question ask that waits for
	// a decision.
	AttentionApproval AttentionKind = "approval"
	// AttentionExecutionFinished reports an execution that succeeded.
	AttentionExecutionFinished AttentionKind = "execution_finished"
	// AttentionExecutionFailed reports an execution that failed.
	AttentionExecutionFailed AttentionKind = "execution_failed"
	// AttentionExecutionInterrupted reports an execution that was stopped.
	AttentionExecutionInterrupted AttentionKind = "execution_interrupted"
	// AttentionSubagentReturned reports a background child session's result
	// arriving in the parent's inbox.
	AttentionSubagentReturned AttentionKind = "subagent_returned"
	// AttentionConnectionLost reports that a working server connection
	// stopped working.
	AttentionConnectionLost AttentionKind = "connection_lost"
	// AttentionConnectionRestored reports that a lost connection works
	// again.
	AttentionConnectionRestored AttentionKind = "connection_restored"
)

// AttentionIntent is one pending "the user is needed" signal. Intents are
// deduplicated per server, session, and kind: at most one live intent exists
// for a key, and a new event for the same key is a no-op until the intent is
// seen or resolved.
type AttentionIntent struct {
	// Server is the attached server the intent belongs to.
	Server string
	// Session is the session the intent is about, empty for connection
	// intents.
	Session protocol.ID
	// Kind is the localized event type.
	Kind AttentionKind
	// Request is the permission or question ID behind an approval intent,
	// so a click can route to the ask. Empty for every other kind.
	Request protocol.ID
	// At is the Unix-millisecond moment the intent last fired. Ordering
	// only.
	At int64
}

// attentionKey identifies one live intent.
type attentionKey struct {
	server  string
	session protocol.ID
	kind    AttentionKind
}

// attentionLog keeps the live intents, oldest first, bounded by the
// documented intent count.
type attentionLog struct {
	intents []AttentionIntent
}

// fire records an intent unless one is already live for its key. It returns
// whether the intent was newly recorded.
func (a *attentionLog) fire(intent AttentionIntent, cap int) bool {
	key := attentionKey{intent.Server, intent.Session, intent.Kind}
	for _, existing := range a.intents {
		if (attentionKey{existing.Server, existing.Session, existing.Kind}) == key {
			return false
		}
	}
	a.intents = append(a.intents, intent)
	for len(a.intents) > cap {
		a.intents = a.intents[1:]
	}
	return true
}

// clear drops every intent of one server and session, the way viewing the
// session does.
func (a *attentionLog) clear(server string, session protocol.ID) {
	kept := a.intents[:0]
	for _, intent := range a.intents {
		if intent.Server == server && intent.Session == session {
			continue
		}
		kept = append(kept, intent)
	}
	a.intents = kept
}

// clearKind drops one key's intent when it is live.
func (a *attentionLog) clearKind(server string, session protocol.ID, kind AttentionKind) {
	kept := a.intents[:0]
	for _, intent := range a.intents {
		if intent.Server == server && intent.Session == session && intent.Kind == kind {
			continue
		}
		kept = append(kept, intent)
	}
	a.intents = kept
}

// clearServer drops every intent of one server, the way detaching it does.
func (a *attentionLog) clearServer(server string) {
	kept := a.intents[:0]
	for _, intent := range a.intents {
		if intent.Server == server {
			continue
		}
		kept = append(kept, intent)
	}
	a.intents = kept
}

// fireAttention records an intent when the suppression rule allows it. A
// session-scoped intent never fires for a session the server currently keeps
// fully synchronized while the app is foreground; connection intents always
// fire.
func (c *Core) fireAttention(server *ServerCore, session protocol.ID, kind AttentionKind, request protocol.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if server == nil {
		return
	}
	if session != "" && c.foreground && server.isFocused(session) {
		return // a focused foreground session never fires
	}
	intent := AttentionIntent{
		Server:  server.id,
		Session: session,
		Kind:    kind,
		Request: request,
		At:      c.now().UnixMilli(),
	}
	c.attention.fire(intent, c.limits.Intents)
	c.changedLocked()
}

// clearAttentionKind drops one key's intent when it is live.
func (c *Core) clearAttentionKind(serverID string, session protocol.ID, kind AttentionKind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := len(c.attention.intents)
	c.attention.clearKind(serverID, session, kind)
	if len(c.attention.intents) != before {
		c.changedLocked()
	}
}
