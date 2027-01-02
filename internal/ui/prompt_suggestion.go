package ui

import (
	"context"

	"github.com/ijkzen/artemis/internal/clientui"
)

// promptSuggestionState reports the open session's prediction eligibility and
// keeps the shell's cached global config values fresh on config stamps.
func (d *Desktop) promptSuggestionState() (string, int64, bool, bool) {
	server, proj, ok := d.activeSession()
	if !ok {
		return "", 0, false, false
	}
	revision := server.ConfigRevision()
	d.refreshPromptPredictionConfigIfStale(server.ConfigStamp(), revision)
	predEnabled := false
	if d.configPromptPrediction != nil {
		predEnabled = *d.configPromptPrediction
	}
	sessionID, seq, eligible := clientui.PromptSuggestionSessionEligible(proj)
	return sessionID, seq, predEnabled, eligible
}

// refreshPromptPredictionConfigIfStale refetches global config values once a
// config revision or ConfigStamp change is observed outside the settings page.
func (d *Desktop) refreshPromptPredictionConfigIfStale(stamp int64, revision string) {
	if d.configDefaultsFetching {
		return
	}
	if stamp != d.configDefaultsFetchedStamp || (revision != "" && revision != d.configDefaultsRevision) {
		d.refreshConfigValues()
	}
}

// startPromptSuggestion issues the read-only prediction POST off the UI
// thread. Cancelling ctx cancels both the HTTP call and the server's model
// stream; deliveries hop back via onMain.
func (d *Desktop) startPromptSuggestion(ctx context.Context, sessionID string, revision int64, deliver func(text string, ok bool)) {
	server, _, ok := d.activeServer()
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
		d.onMain(func() {
			deliver(text, show)
		})
	}()
}
