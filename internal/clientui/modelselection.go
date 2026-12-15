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
// catalog no longer offers, or whose provider is unavailable, skips out.
func ResolveModelSelection(own, agentModel, configured string, recent []string, models []ModelOption) string {
	if own != "" {
		return own
	}
	for _, candidate := range []string{agentModel, configured} {
		if candidate != "" && usableModel(models, candidate) {
			return candidate
		}
	}
	for _, candidate := range recent {
		if candidate != "" && usableModel(models, candidate) {
			return candidate
		}
	}
	for _, model := range models {
		if !model.Unavailable {
			return model.Reference
		}
	}
	return ""
}

// PushRecentModel moves one model to the front of the remembered list:
// duplicates collapse, the list keeps the reference's five, and a level
// variant remembers its base model.
func PushRecentModel(recent []string, reference string, limit int) []string {
	base, variant := clientcore.SplitModelReference(reference)
	if base == "" || variant != "" {
		return recent
	}
	out := make([]string, 0, len(recent)+1)
	out = append(out, base)
	for _, item := range recent {
		if item != base {
			out = append(out, item)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// usableModel reports whether a reference names a catalog model the picker
// can choose.
func usableModel(models []ModelOption, reference string) bool {
	base, _ := clientcore.SplitModelReference(reference)
	if base == "" {
		return false
	}
	for _, model := range models {
		if model.Reference == base {
			return !model.Unavailable
		}
	}
	return false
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
