package clientui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/protocol"
)

// The pending badge one source of truth serves every place a shell shows it:
// the session list rows, the workspace cards, the server switcher, and the
// composer's chip. Focused sessions count from their projection's pending
// asks; the sessions the core tracks at summary level count one per live
// approval attention intent — the core deduplicates intents per session, so
// the count is the number of sessions waiting, the only number the summary
// level carries.

// PendingBySession counts one server's pending asks by session ID.
func PendingBySession(server *clientcore.ServerCore, core *clientcore.Core) map[string]int {
	counts := map[string]int{}
	if server == nil {
		return counts
	}
	// Focused sessions carry their exact pending count in the projection.
	for _, id := range server.Focus() {
		if proj, ok := server.Session(id); ok {
			counts[string(id)] = len(proj.Permissions) + len(proj.Questions)
		}
	}
	// Every other session shows the intent the core keeps for it.
	for _, intent := range core.Attention() {
		if intent.Server != server.ID() || intent.Session == "" {
			continue
		}
		if _, focused := counts[string(intent.Session)]; focused {
			continue
		}
		if intent.Kind == clientcore.AttentionApproval {
			counts[string(intent.Session)]++
		}
	}
	return counts
}

// PendingTotal sums one server's per-session pending counts.
func PendingTotal(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// PendingOf is one session's pending count under the derived counts.
func PendingOf(counts map[string]int, session string) int {
	return counts[session]
}

// PendingLabel names a pending count the way the catalog words it: one ask
// reads only "awaiting approval", more append the count. Every pending
// badge's visible text and accessible label share it, so the two shells
// cannot drift apart.
func PendingLabel(c *ui.Context, count int) string {
	if count <= 1 {
		return clienttext.Msg(c, "mobile.pendingTag", nil)
	}
	return clienttext.Msg(c, "mobile.pendingCount", map[string]any{"count": count})
}

// SessionUnread reports whether a wire session carries an unread marker: the
// newest completion the user has not opened.
func SessionUnread(session protocol.Session) bool {
	_, ok := session.UnreadAt.Get()
	return ok
}
