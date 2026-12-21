package clientcore

// Limits are the documented client-core bounds. The desktop and mobile
// profiles carry the spec's two sizes; every field has a non-zero default so
// a zero Limits still enforces bounds.
type Limits struct {
	// FocusPerServer is how many sessions one server may keep fully
	// synchronized: four on desktop, two on mobile.
	FocusPerServer int
	// MessagesPerSession and MessageBytesPerSession bound a focused
	// session's message projection: 200 messages or 2 MiB, whichever cuts
	// first. Past the bound the oldest messages drop.
	MessagesPerSession     int
	MessageBytesPerSession int64
	// SummariesPerServer bounds the session summary list at 500.
	SummariesPerServer int
	// BufferEvents and BufferBytes are the global feed's initial-sync
	// buffer bounds: 4096 events / 4 MiB on desktop, 2048 / 2 MiB on
	// mobile. They configure the connection's fast-path buffer.
	BufferEvents int
	BufferBytes  int64
	// Intents bounds the attention intent list at 100. Past the bound the
	// oldest intents drop.
	Intents int
	// LiveServers bounds how many servers may be attached at once: eight.
	LiveServers int
	// DisablePTY turns off PTY replay storage on mobile.
	DisablePTY bool
	// PTYRings bounds how many PTY replay rings the client keeps: four on
	// desktop and none on mobile.
	PTYRings int
	// PTYRingBytes is each ring's size: 1 MiB.
	PTYRingBytes int64
	// CacheBytes is the global image/layout/preview cache budget: 64 MiB on
	// desktop, 32 MiB on mobile.
	CacheBytes int64
}

// DesktopLimits is the desktop profile.
func DesktopLimits() Limits {
	return Limits{
		FocusPerServer:         4,
		MessagesPerSession:     200,
		MessageBytesPerSession: 2 << 20,
		SummariesPerServer:     500,
		BufferEvents:           4096,
		BufferBytes:            4 << 20,
		Intents:                100,
		LiveServers:            8,
		PTYRings:               4,
		PTYRingBytes:           1 << 20,
		CacheBytes:             64 << 20,
	}
}

// MobileLimits is the mobile profile.
func MobileLimits() Limits {
	return Limits{
		// Two focused sessions — the open one and the subagent panel's
		// child — the desktop side pane's hold; everything else stays
		// bounded like the rest of the profile.
		FocusPerServer:         2,
		MessagesPerSession:     100,
		MessageBytesPerSession: 1 << 20,
		SummariesPerServer:     500,
		BufferEvents:           2048,
		BufferBytes:            2 << 20,
		Intents:                100,
		LiveServers:            8,
		DisablePTY:             true,
		CacheBytes:             32 << 20,
	}
}

// fill replaces zero fields with the documented desktop defaults, so a
// partially configured Limits still bounds everything.
func (l Limits) fill() Limits {
	defaults := DesktopLimits()
	if l.FocusPerServer <= 0 {
		l.FocusPerServer = defaults.FocusPerServer
	}
	if l.MessagesPerSession <= 0 {
		l.MessagesPerSession = defaults.MessagesPerSession
	}
	if l.MessageBytesPerSession <= 0 {
		l.MessageBytesPerSession = defaults.MessageBytesPerSession
	}
	if l.SummariesPerServer <= 0 {
		l.SummariesPerServer = defaults.SummariesPerServer
	}
	if l.BufferEvents <= 0 {
		l.BufferEvents = defaults.BufferEvents
	}
	if l.BufferBytes <= 0 {
		l.BufferBytes = defaults.BufferBytes
	}
	if l.Intents <= 0 {
		l.Intents = defaults.Intents
	}
	if l.LiveServers <= 0 {
		l.LiveServers = defaults.LiveServers
	}
	if l.DisablePTY {
		l.PTYRings = 0
		l.PTYRingBytes = 0
	} else {
		if l.PTYRings <= 0 {
			l.PTYRings = defaults.PTYRings
		}
		if l.PTYRingBytes <= 0 {
			l.PTYRingBytes = defaults.PTYRingBytes
		}
	}
	if l.CacheBytes <= 0 {
		l.CacheBytes = defaults.CacheBytes
	}
	return l
}
