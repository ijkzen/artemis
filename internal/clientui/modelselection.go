package clientui

import (
	"strings"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The composer's selection resolution, the reference's chains: what the chip
// shows is not just the stored pick but the pick resolved through the
// configured defaults and the remembered choices. The shells call these with
// their own sources; the rules live here once.

// defaultAgentID is the built-in agent profile a session runs without an
// explicit pick (protocol.DefaultAgentID; this layer names no protocol).
const defaultAgentID = "build"

// ResolveAgentSelection resolves the agent picker's value: the session's or
// draft's own pick, else the config's default agent, else the built-in
// default. The reference's picker never shows a "default" placeholder — it
// names the profile the session will run.
func ResolveAgentSelection(own, configured string) string {
	if own != "" {
		return own
	}
	if configured != "" {
		return configured
	}
	return defaultAgentID
}

// ResolveModelSelection resolves the model picker's value: the stored pick,
// else the agent's configured model, else the config's default model, else
// the most recent explicit choice that is still usable, else the first
// usable catalog model. recent is most-recent-first; a remembered model the
// catalog no longer offers, or whose provider is unavailable, skips out. A
// remembered reasoning level travels with its model and drops back to the
// model's default when the catalog no longer offers it.
func ResolveModelSelection(own, agentModel, configured string, recent []string, models []ModelOption) string {
	if own != "" {
		return own
	}
	for _, candidate := range []string{agentModel, configured} {
		if resolved, ok := ResolveUsableModel(models, candidate); ok {
			return resolved
		}
	}
	for _, candidate := range recent {
		if resolved, ok := ResolveUsableModel(models, candidate); ok {
			return resolved
		}
	}
	for _, model := range models {
		if !model.Unavailable {
			return model.Reference
		}
	}
	return ""
}

// PushRecentModel moves one model selection — its reasoning level included —
// to the front of the remembered list: entries for the same base model
// collapse into the latest choice, and the list keeps limit entries. An
// empty or default variant stores the model without an overlay.
func PushRecentModel(recent []string, reference string, limit int) []string {
	base, variant := clientcore.SplitModelReference(reference)
	if base == "" {
		return recent
	}
	selection := clientcore.JoinModelReference(base, variant)
	out := make([]string, 0, len(recent)+1)
	out = append(out, selection)
	for _, item := range recent {
		itemBase, _ := clientcore.SplitModelReference(item)
		if itemBase == base {
			continue
		}
		out = append(out, item)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ResolveUsableModel resolves a reference to the selection the picker can
// choose: its base model must be in the catalog and available, and its
// variant, when present, must still be one of the model's reasoning levels.
// A variant the catalog dropped falls back to the model without an overlay,
// so a remembered model outlives an edited level list.
func ResolveUsableModel(models []ModelOption, reference string) (string, bool) {
	base, variant := clientcore.SplitModelReference(reference)
	if base == "" {
		return "", false
	}
	model, ok := modelFor(models, base)
	if !ok || model.Unavailable {
		return "", false
	}
	if variant == "" {
		return model.Reference, true
	}
	for _, level := range model.Levels {
		if level == variant {
			return clientcore.JoinModelReference(model.Reference, variant), true
		}
	}
	return model.Reference, true
}

// LiveModelInput names the inputs of the composer model chip's displayed
// selection.
type LiveModelInput struct {
	// SessionModel is an open session's durable model pair; read when Draft
	// is false.
	SessionModel string
	// DraftModel is the draft's own local model pick; read when Draft is true.
	DraftModel string
	// Draft is true while composing a not-yet-created session.
	Draft bool
	// WorkspaceLast is the project's last manually chosen pair on the server,
	// used only for drafts (new sessions seed it verbatim at creation).
	WorkspaceLast string
	// ResolvedDefault is the server's effective model pair from
	// GET /workspaces/{id}/resolved-model for the default fallback case (when
	// neither session.model, draft.model, nor WorkspaceLast supplies one).
	// Used only when ResolvedDefaultReady is true.
	ResolvedDefault      string
	ResolvedDefaultReady bool
	// AgentDefault is the active profile's coupled default pair used only as
	// the transient preview before ResolvedDefault lands.
	AgentDefault  string
	ConfigDefault string
	Models        []ModelOption
}

// ResolveLiveModel resolves the pair the composer chip displays so it equals
// what the server actually runs:
//  1. An open session with a non-empty session.model runs and shows its own
//     pair verbatim.
//  2. A draft with an explicit draft.model shows that pair (PATCHed onto the
//     session before the first prompt); else a draft with a non-empty project
//     last-manual pair shows it verbatim (seeded into session.model at
//     creation).
//  3. Otherwise (an untouched session's default chain, or an unselected draft
//     with no project pair) the chip shows the server's authoritative
//     resolution ResolvedDefault — the exact modelRequestFor + catalog
//     resolution a turn uses. While that answer is still in flight it shows a
//     local preview from AgentDefault/ConfigDefault/first model, never a
//     client-local cross-project recent list.
func ResolveLiveModel(in LiveModelInput) string {
	if !in.Draft {
		if in.SessionModel != "" {
			return in.SessionModel
		}
		if in.ResolvedDefaultReady {
			return in.ResolvedDefault
		}
		return ResolveModelSelection("", in.AgentDefault, in.ConfigDefault, nil, in.Models)
	}
	if in.DraftModel != "" {
		return in.DraftModel
	}
	if in.WorkspaceLast != "" {
		return in.WorkspaceLast
	}
	if in.ResolvedDefaultReady {
		return in.ResolvedDefault
	}
	return ResolveModelSelection("", in.AgentDefault, in.ConfigDefault, nil, in.Models)
}

// modelGroup is one provider's slice of the catalog: the label the group
// header shows and its models, title-sorted as the reference's list is.
type modelGroup struct {
	provider string
	title    string
	models   []ModelOption
}

// groupCatalogModels splits the catalog into per-provider groups in the
// catalog's first-seen order, each group's models sorted by title.
func groupCatalogModels(models []ModelOption, title func(id string) string) []modelGroup {
	var groups []modelGroup
	index := map[string]int{}
	for _, model := range models {
		at, ok := index[model.ProviderID]
		if !ok {
			at = len(groups)
			index[model.ProviderID] = at
			name := model.ProviderID
			if title != nil {
				name = title(model.ProviderID)
			}
			groups = append(groups, modelGroup{provider: model.ProviderID, title: name})
		}
		groups[at].models = append(groups[at].models, model)
	}
	for _, group := range groups {
		sort := group.models
		for i := 1; i < len(sort); i++ {
			for j := i; j > 0 && strings.ToLower(sort[j].Title) < strings.ToLower(sort[j-1].Title); j-- {
				sort[j], sort[j-1] = sort[j-1], sort[j]
			}
		}
	}
	return groups
}
