package mobileui

import (
	"context"
	"encoding/json"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The Settings pages' config data: the active server's redacted resolution,
// fetched once per server and shared by the About page's release channel
// and the Config page's form. The desktop keeps the same shape; the shell
// reaches the wire through clientkit only.

// mobileConfigDiagnostic is one diagnostic for the Config page.
type mobileConfigDiagnostic struct {
	severity, code, message string
}

// mobileConfigView is the fetched redacted resolution the pages show.
type mobileConfigView struct {
	revision, scope     string
	model, defaultAgent string
	channel             string
	defaultTimeoutMs    int64
	maxTimeoutMs        int64
	sources             int
	diagnostics         []mobileConfigDiagnostic
}

// refreshConfig fetches the redacted resolution once per server. The tried
// mark goes on before the fetch leaves, so a repaint during the fetch does
// not start a second one; the view rebuilds from the answer on the UI
// thread.
func (m *Mobile) refreshConfig(server *clientcore.ServerCore) {
	serverID := server.ID()
	m.mu.Lock()
	if m.configTried == nil {
		m.configTried = map[string]bool{}
	}
	m.configTried[serverID] = true
	m.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.configErr = err.Error()
				// Leaving the config page resets the marks; the late answer
				// rebuilds the map instead of writing into the nil one.
				if m.configTried == nil {
					m.configTried = map[string]bool{}
				}
				m.configTried[serverID] = false
				m.mu.Unlock()
				return
			}
			m.configErr = ""
			// The view is built from the revision's fields alone; the pages
			// never name the wire type.
			view := &mobileConfigView{
				revision: revision.Revision,
				scope:    string(revision.Scope),
				sources:  len(revision.Sources),
			}
			for _, diagnostic := range revision.Diagnostics {
				view.diagnostics = append(view.diagnostics, mobileConfigDiagnostic{
					severity: string(diagnostic.Severity),
					code:     diagnostic.Code,
					message:  diagnostic.Message,
				})
			}
			for key, into := range map[string]*string{
				"model":         &view.model,
				"defaultAgent":  &view.defaultAgent,
				"updateChannel": &view.channel,
			} {
				if raw, ok := revision.Values[key]; ok {
					_ = json.Unmarshal(raw, into)
				}
			}
			if raw, ok := revision.Values["shell"]; ok {
				var shell any
				if err := json.Unmarshal(raw, &shell); err == nil {
					view.defaultTimeoutMs, view.maxTimeoutMs = shellTimeouts(shell)
				}
			}
			m.configDoc = view
			m.mu.Unlock()
		})
	}()
}

// shellTimeouts reads the shell timeout values out of a decoded shell
// object.
func shellTimeouts(shell any) (defaultMs, maxMs int64) {
	object, ok := shell.(map[string]any)
	if !ok {
		return 0, 0
	}
	if value, ok := object["defaultTimeoutMs"].(float64); ok {
		defaultMs = int64(value)
	}
	if value, ok := object["maxTimeoutMs"].(float64); ok {
		maxMs = int64(value)
	}
	return defaultMs, maxMs
}

// patchConfigValues patches the global allowlist off-thread; the result
// lands under the shell's lock as the pages' note or error.
func (m *Mobile) patchConfigValues(server *clientcore.ServerCore, values clientkit.ConfigPatchValues) {
	go func() {
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.configErr = err.Error()
				m.configNote = ""
			} else {
				m.configErr = ""
				m.configNote = msgNow("settings.config.applied", nil)
				delete(m.configTried, server.ID())
			}
			m.mu.Unlock()
			if err == nil {
				m.refreshConfigValues()
			}
		})
	}()
}

// applyChannel patches the update channel. It runs off the UI thread.
func (m *Mobile) applyChannel(server *clientcore.ServerCore, channel string) {
	m.mu.Lock()
	m.configChannelBusy = true
	m.mu.Unlock()
	go func() {
		values := clientkit.ConfigPatchValues{UpdateChannel: &channel}
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		m.onMain(func() {
			m.mu.Lock()
			m.configChannelBusy = false
			if err != nil {
				m.configErr = err.Error()
			} else {
				m.configErr = ""
				m.configNote = msgNow("settings.config.applied", nil)
				delete(m.configTried, server.ID())
			}
			m.mu.Unlock()
			if err == nil {
				m.refreshConfigValues()
			}
		})
	}()
}
