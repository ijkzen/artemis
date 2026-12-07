package mobileui

// Suspend parks every attached server: the connections close their streams
// and stop delivering. The app's platform hook calls it when the app leaves
// the foreground.
func (m *Mobile) Suspend() {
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
	_ = m.core.Close()
}
