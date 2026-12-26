package mobileui

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// pullRefreshTimeout bounds one pull-to-refresh gesture end to end so an
// unresponsive network or a reconnect that never lands cannot leave the
// indicator spinning forever.
const (
	pullRefreshTimeout   = 15 * time.Second
	pullTargetWorkspaces = "workspaces"
	pullTargetSessions   = "sessions"
)

// pullToRefresh binds MyGo's native pull-to-refresh to one list's scroll
// element. Tests sharing a process substitute an instance binder so parallel
// Testers never race on MyGo v0.11.1's package-global refreshPainter.
func (m *Mobile) pullToRefresh(key string, e ui.Element, s *ui.RefreshState) bool {
	if m.bindPullRefresh != nil {
		return m.bindPullRefresh(key, e, s)
	}
	return e.PullToRefresh(s)
}

// startPullRefresh runs a pull-to-refresh gesture's work off the UI thread.
// MyGo's PullToRefresh has already set st.Refreshing = true when it reports
// the pull; runPullRefresh retracts it via onMain once finished.
func (m *Mobile) startPullRefresh(server *clientcore.ServerCore, st *ui.RefreshState) {
	st.Refreshing = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pullRefreshTimeout)
		defer cancel()
		m.runPullRefresh(ctx, server, st)
	}()
}

// runPullRefresh refreshes the server's workspace and session lists in place
// while live or degraded. While offline or parked it kicks an immediate
// reconnect (leaving suspension and cutting backoff waits) and lets the
// handshake's full sync land; once Live it refreshes once more through
// ServerCore.RefreshLists so the indicator retracts only after the rows are
// applied. Terminal authorization/protocol failures stop promptly.
func (m *Mobile) runPullRefresh(ctx context.Context, server *clientcore.ServerCore, st *ui.RefreshState) {
	defer m.onMain(func() { st.Refreshing = false })
	if server == nil {
		return
	}
	if listsOnlineState(server.State()) {
		err := server.RefreshLists(ctx)
		if err == nil {
			return
		}
		logf("pull to refresh lists: %v", err)
		if listsOnlineState(server.State()) {
			return
		}
	}

	// Subscribe before kicking the connection so no Live or terminal state
	// transition between the kick and the wait is missed.
	changes, unsubscribe := m.core.Subscribe()
	defer unsubscribe()
	m.core.SetForeground(true)
	conn := server.Connection()
	// Resume leaves suspension (and cuts backoff otherwise); Foreground and
	// Connect make a parked or disconnected attempt start right now.
	conn.Resume()
	conn.Foreground()
	if err := conn.Connect(); err != nil {
		logf("pull to refresh reconnect: %v", err)
		return
	}
	for {
		state := server.State()
		switch {
		case state == clientkit.StateLive:
			// The handshake already delivered its lists; RefreshLists also
			// waits for ServerCore's owner barrier so the refreshed rows are
			// visible before the indicator goes away.
			if err := server.RefreshLists(ctx); err != nil {
				logf("pull to refresh lists after reconnect: %v", err)
			}
			return
		case state.Terminal() && state != clientkit.StateSuspended:
			// Auth, pin, protocol, and relay-denial failures park until the
			// user fixes them; StateSuspended is excluded because Resume is
			// processed asynchronously and the state may not have moved yet.
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
		}
	}
}

func listsOnlineState(state clientkit.State) bool {
	return state == clientkit.StateLive || state == clientkit.StateDegraded
}
