package clientui

import (
	"context"
	"strconv"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// PromptSuggestionSessionEligible reports whether a session projection can
// host a next-prompt suggestion: a root session that is not busy, has no
// running execution, and has no pending permission/question/compaction.
func PromptSuggestionSessionEligible(proj clientcore.SessionProjection) (string, int64, bool) {
	if proj.Session.ParentID.Set && proj.Session.ParentID.Value != "" {
		return "", 0, false
	}
	if proj.Session.Depth.Set && proj.Session.Depth.Value != 0 {
		return "", 0, false
	}
	if string(proj.Session.Status) == "busy" {
		return "", 0, false
	}
	if proj.Execution != nil && string(proj.Execution.Status) == "running" {
		return "", 0, false
	}
	if len(proj.Questions) > 0 || len(proj.Permissions) > 0 || proj.Compacting != nil {
		return "", 0, false
	}
	if len(proj.Inbox) > 0 {
		// Already-queued inbox items are what runs next, not a guess.
		return "", 0, false
	}
	return string(proj.Session.ID), proj.Watermark, true
}

// PromptSuggestionController holds one composer's ephemeral next-prompt
// suggestion. It is only touched on the UI thread (build, key/click handlers,
// and deliveries dispatched through onMain). Nothing here is persisted.
type PromptSuggestionController struct {
	// Start launches an async prediction query and later invokes deliver on
	// the UI thread. Nil disables suggestions entirely.
	Start func(ctx context.Context, sessionID string, revision int64, deliver func(text string, ok bool))

	key         string
	text        string
	lastAttempt string
	displayable bool
	cancel      context.CancelFunc
	seq         uint64
}

// Sync reconciles the controller with the current build's session, durable
// revision, and draft state. It at most one query in flight and never retries
// a failed or suppressed key for the same revision (no per-frame request storm).
func (c *PromptSuggestionController) Sync(sessionID string, revision int64, enabled, idle, draftEmpty bool) {
	key := ""
	if sessionID != "" {
		key = sessionID + "\x00" + strconv.FormatInt(revision, 10)
	}
	if key != c.key {
		c.cancelFlight()
		c.key = key
		c.text = ""
		c.lastAttempt = ""
	}
	eligible := c.Start != nil && enabled && idle && sessionID != "" && draftEmpty
	c.displayable = eligible
	if !eligible {
		c.cancelFlight()
		return
	}
	if c.text != "" || c.lastAttempt == key {
		return
	}
	c.lastAttempt = key
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.seq++
	seq := c.seq
	keyCopy := key
	c.Start(ctx, sessionID, revision, func(text string, ok bool) {
		if c.seq != seq || c.key != keyCopy {
			return
		}
		c.cancel = nil
		if ok && text != "" {
			c.text = text
		}
	})
}

// Display returns the suggestion to render as ghost text (or as a chip), or
// empty when none should show right now.
func (c *PromptSuggestionController) Display(draftEmpty bool) string {
	if !c.displayable || !draftEmpty || c.key == "" || c.text == "" {
		return ""
	}
	return c.text
}

// Accept consumes the current suggestion for insertion into the draft. It
// suppresses re-fetching the same revision on this controller.
func (c *PromptSuggestionController) Accept() string {
	if !c.displayable {
		return ""
	}
	text := c.text
	c.cancelFlight()
	c.text = ""
	c.lastAttempt = c.key
	return text
}

// Reset clears any suggestion and cancels in-flight work (session teardown).
func (c *PromptSuggestionController) Reset() {
	c.cancelFlight()
	c.key = ""
	c.text = ""
	c.lastAttempt = ""
	c.displayable = false
}

func (c *PromptSuggestionController) cancelFlight() {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
		c.seq++
	}
}
