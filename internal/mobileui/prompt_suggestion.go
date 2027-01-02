package mobileui

import (
	"context"

	"github.com/ijkzen/artemis/internal/clientui"
)

// promptSuggestionState reports the open session's prediction eligibility and
// keeps the shell's cached global config values fresh on config stamps.
func (m *Mobile) promptSuggestionState() (string, int64, bool, bool) {
	server, serverID, ok := m.activeServer()
	if !ok {
		return "", 0, false, false
	}
	m.mu.Lock()
	fetching := m.configValuesFetching
	fetchedStamp := m.configValuesFetchedStamp
	shownRevision := m.composerConfig[serverID].revision
	predEnabled := false
	if d, exists := m.composerConfig[serverID]; exists && d.promptPrediction != nil {
		predEnabled = *d.promptPrediction
	}
	m.mu.Unlock()
	revision := server.ConfigRevision()
	if !fetching && (fetchedStamp != server.ConfigStamp() || (revision != "" && revision != shownRevision)) {
		m.refreshConfigValues()
	}
	_, proj, hasSession := m.activeSession()
	if !hasSession {
		return "", 0, predEnabled, false
	}
	sessionID, seq, eligible := clientui.PromptSuggestionSessionEligible(proj)
	return sessionID, seq, predEnabled, eligible
}

// startPromptSuggestion issues the read-only prediction POST off the UI
// thread. Cancelling ctx cancels both the HTTP call and the server's model
// stream; deliveries hop back via onMain.
func (m *Mobile) startPromptSuggestion(ctx context.Context, sessionID string, revision int64, deliver func(text string, ok bool)) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		res, err := server.Connection().PredictPrompt(ctx, sessionID, revision)
		text, show := "", false
		if err == nil && res != nil && res.Decision == "show" && len(res.Candidates) > 0 {
			text, show = res.Candidates[0].Text, true
		}
		if ctx.Err() != nil {
			return
		}
		m.onMain(func() {
			deliver(text, show)
		})
	}()
}
