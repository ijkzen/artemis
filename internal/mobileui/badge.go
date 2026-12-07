package mobileui

import (
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// The pending badge one source of truth serves in every place the shell
// shows it: above the composer on the session page, on the session list
// rows, on the workspace cards, in the server switcher, and on the Sessions
// tab. Focused sessions count from their projection's pending asks; the
// sessions the core tracks at summary level count one per live approval
// attention intent — the core deduplicates intents per session, so the count
// is the number of sessions waiting, the only number the summary level
// carries.

// pendingBySession counts one server's pending asks by session ID.
func pendingBySession(server *clientcore.ServerCore, core *clientcore.Core) map[string]int {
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

// pendingTotal sums one server's per-session pending counts.
func pendingTotal(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// pendingBadgeText is a badge's text: the count alone; zero renders nothing.
func pendingBadgeText(n int) string {
	if n <= 0 {
		return ""
	}
	return itoa(n)
}

// sessionPending is one session's pending count under the derived counts.
func sessionPending(counts map[string]int, session protocol.ID) int {
	return counts[string(session)]
}
