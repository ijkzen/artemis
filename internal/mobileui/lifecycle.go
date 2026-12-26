package mobileui

// onAppInactive follows the notifications preference on backgrounding:
// with notifications on, connections stay open for as long as the OS keeps
// the process alive and only the core's foreground flag drops so background
// intents can fire. With notifications off, streams suspend as before.
func (m *Mobile) onAppInactive() {
	m.pauseServerScanner()
	m.flushComposerDraft()
	if m.notificationsEnabled() {
		m.core.SetForeground(false)
		return
	}
	m.Suspend()
}

func (m *Mobile) onAppActive() {
	m.resumeServerScanner()
	m.Resume()
	m.mu.Lock()
	u := m.updater
	m.mu.Unlock()
	if u != nil {
		u.onForeground()
	}
}

// Suspend parks every attached server: the connections close their streams
// and stop delivering.
func (m *Mobile) Suspend() {
	m.flushComposerDraft()
	for _, serverID := range m.core.Servers() {
		server, err := m.core.Server(serverID)
		if err != nil {
			continue
		}
		server.Connection().Suspend()
	}
	m.core.SetForeground(false)
}

// Resume reconnects every suspended server and syncs the focused sessions
// with gap fill: each connection re-attaches the global feed, re-reads the
// lists, and re-syncs every focused session from its watermark. The app's
// platform hook calls it when the app returns to the foreground.
func (m *Mobile) Resume() {
	m.core.SetForeground(true)
	for _, serverID := range m.core.Servers() {
		server, err := m.core.Server(serverID)
		if err != nil {
			continue
		}
		server.Connection().Resume()
	}
}

// Foreground cuts every connection's backoff wait, so a reconnect attempt
// happens now instead of on the schedule.
func (m *Mobile) Foreground() {
	for _, serverID := range m.core.Servers() {
		server, err := m.core.Server(serverID)
		if err != nil {
			continue
		}
		server.Connection().Foreground()
	}
}

// NetworkOnline cuts every connection's backoff wait after the platform
// reports the network back.
func (m *Mobile) NetworkOnline() {
	m.Foreground()
}

// MemoryPressure drops the documented caches in the documented order —
// images, markdown layouts, previews — and then the projections of every
// unfocused session. The app's platform hook calls it when the system
// warns.
func (m *Mobile) MemoryPressure() {
	m.core.MemoryPressure()
}

// Close detaches the core and forgets nothing durable. The app calls it on
// quit.
func (m *Mobile) Close() {
	m.closeServerScanner()
	if m.notifyStop != nil {
		m.notifyStop()
		m.notifyStop = nil
	}
	_ = m.core.Close()
}
