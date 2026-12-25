package permission

import (
	"strings"
)

// Check is one (action, resource) pair a tool call needs decided. A call may
// produce several checks; the gate combines them with deny > ask > allow.
type Check struct {
	// Action is the permission action, for example "read".
	Action string
	// Resource is the exact, normalized resource the request carries. For a
	// path it is the canonical absolute path.
	Resource string
	// Candidates are the values matched against rules. Path checks supply the
	// session-relative and canonical absolute forms so either style of rule
	// matches. Empty means Resource is the only candidate.
	Candidates []string
	// FoldCase folds case for filesystems that compare names without it.
	FoldCase bool
	// ReasonHint overrides the ask's reason. The external-directory check
	// sets it so the request says why it is asking.
	ReasonHint Reason
	// SavedPatterns are deterministic "always" patterns the tool derived for
	// this resource. When set, the gate uses them instead of deriving one.
	SavedPatterns []string
	// NoSavedPattern suppresses "always" even when the action normally has a
	// deterministic pattern. A dynamic shell path or an unanalyzable program
	// uses it.
	NoSavedPattern bool
	// AskByDefault makes only a configured rule decide this check: the base
	// layer's blanket allow does not apply. An MCP tool uses it, because every
	// MCP call asks by default while a global or project rule may still allow
	// or deny it.
	AskByDefault bool
	// IgnoreSaved excludes durable "always" rules from this check. A changed
	// MCP tool definition uses it: the earlier approval covered a definition
	// the server no longer advertises, so only a fresh reply can allow the
	// call. A configured rule still decides as usual.
	IgnoreSaved bool
}

func (c Check) candidates() []string {
	if len(c.Candidates) > 0 {
		return c.Candidates
	}
	return []string{c.Resource}
}

// Policy action names. The local OpenCode checkout calls the action
// "permission" while the published docs call it "tool.use"; both are accepted
// for the same v1 tool-call policy.
const (
	PolicyActionToolUse    = "tool.use"
	PolicyActionPermission = "permission"
)

// Policy is one hard-deny statement. Policies run after rules and saved
// rules; a final deny blocks the call and never produces a request.
type Policy struct {
	Action   string
	Resource string
	Effect   Effect
}

// Evaluator applies the ordered rule layers and the policy lists.
type Evaluator struct {
	layers [][]Rule
	// Policies are evaluated in order, project first and global second, so a
	// later global statement is broader. Within one list the last match wins.
	policies []Policy
}

// Config supplies the evaluator's layers. A nil Base means DefaultRules; an
// empty non-nil slice means no base rules. Layers are applied in order and
// the last matching rule wins across all of them.
type Config struct {
	Base     []Rule
	Global   []Rule
	Project  []Rule
	Agent    []Rule
	Policies []Policy
}

// NewEvaluator builds an evaluator from cfg.
func NewEvaluator(cfg Config) *Evaluator {
	base := cfg.Base
	if base == nil {
		base = DefaultRules()
	}
	layers := [][]Rule{base, cfg.Global, cfg.Project, cfg.Agent}
	return &Evaluator{layers: layers, policies: cfg.Policies}
}

// Evaluation is the outcome of one check before saved rules and required are
// applied.
type Evaluation struct {
	Effect Effect
	Reason Reason
}

// Evaluate applies the rule layers to one action and candidate set. The last
// matching rule wins; an action no rule matches asks by default.
func (e *Evaluator) Evaluate(action string, candidates []string, foldCase bool) Evaluation {
	out := Evaluation{Effect: Ask, Reason: ReasonDefault}
	if isPathAction(action) {
		candidates = normalizePathCandidates(candidates, foldCase)
	}
	return e.evaluateLayers(e.layers, action, candidates, foldCase, out)
}

// EvaluateCheck evaluates one check, honoring its AskByDefault flag. An
// ask-by-default action skips the base layer, so only configured rules can
// decide it: the built-in blanket allow never covers an MCP tool.
func (e *Evaluator) EvaluateCheck(check Check) Evaluation {
	action, candidates, foldCase := check.Action, check.candidates(), check.FoldCase
	if !check.AskByDefault {
		return e.Evaluate(action, candidates, foldCase)
	}
	if isPathAction(action) {
		candidates = normalizePathCandidates(candidates, foldCase)
	}
	out := Evaluation{Effect: Ask, Reason: ReasonMCPTool}
	return e.evaluateLayers(e.layers[1:], action, candidates, foldCase, out)
}

// WithAgentRules returns an evaluator with the given rules appended as one
// more agent layer, after the configured one. The session's profile rules
// ride the request, not the server-wide configuration, so the gate builds
// this per request; the shared base layers and policies are read-only and
// safe to share. Empty rules return the receiver unchanged.
func (e *Evaluator) WithAgentRules(rules []Rule) *Evaluator {
	if len(rules) == 0 {
		return e
	}
	layers := make([][]Rule, len(e.layers)+1)
	copy(layers, e.layers)
	layers[len(e.layers)] = rules
	return &Evaluator{layers: layers, policies: e.policies}
}

// evaluateLayers runs the last-match-wins pass over layers starting from out.
func (e *Evaluator) evaluateLayers(layers [][]Rule, action string, candidates []string, foldCase bool, out Evaluation) Evaluation {
	for _, layer := range layers {
		for i := range layer {
			rule := &layer[i]
			if !rule.Matches(action, candidates, foldCase) {
				continue
			}
			out.Effect = rule.Effect
			switch {
			case rule.Sensitive:
				out.Reason = ReasonSensitiveFile
			case rule.Layer == LayerBase:
				out.Reason = ReasonDefault
			default:
				out.Reason = ReasonRule
			}
		}
	}
	return out
}

// PolicyDenies reports whether the hard-deny policy list finally denies the
// action and resource. A final allow only cancels an earlier deny.
func (e *Evaluator) PolicyDenies(action, resource string, foldCase bool) bool {
	if isPathAction(action) {
		resource = normalizePathResource(resource, foldCase)
	}
	target := action + ":" + resource
	denied := false
	for _, policy := range e.policies {
		switch policy.Action {
		case PolicyActionToolUse, PolicyActionPermission:
		default:
			// Reserved policy actions do not apply to a v1 tool call.
			continue
		}
		if !matchPattern(policy.Resource, target, foldCase) {
			continue
		}
		denied = policy.Effect == Deny
	}
	return denied
}

// normalizePathResource converts a path resource to the slash-separated,
// case-folded form rule matching uses.
func normalizePathResource(resource string, foldCase bool) string {
	normalized := strings.ReplaceAll(resource, `\`, "/")
	if foldCase {
		normalized = strings.ToLower(normalized)
	}
	return normalized
}

func normalizePathCandidates(candidates []string, foldCase bool) []string {
	normalized := make([]string, len(candidates))
	for i, candidate := range candidates {
		normalized[i] = normalizePathResource(candidate, foldCase)
	}
	return normalized
}

// isPathAction reports whether the action's resource is a filesystem path.
func isPathAction(action string) bool {
	switch action {
	case ActionRead, ActionEdit, ActionExternalDirectory:
		return true
	default:
		return false
	}
}

// WhollyDenied reports whether action is denied for every resource. It is a
// conservative check for hiding a tool: a later allow or ask for any resource
// means a call can still proceed (or be decided), so the tool stays visible.
func (e *Evaluator) WhollyDenied(action string) bool {
	denied := false
	for _, layer := range e.layers {
		for i := range layer {
			rule := &layer[i]
			if !matchPattern(rule.Action, action, false) {
				continue
			}
			switch {
			case rule.Effect == Deny && rule.Resource == "*":
				denied = true
			case rule.Effect != Deny:
				// A later allow or ask for any resource means the action is
				// not denied wholesale.
				denied = false
			}
		}
	}
	return denied
}

// AccessSummary summarizes a visible action for settings display (actions
// already hidden by WhollyDenied are never summarized). It returns "ask" when
// a general resource asks by default, "partial" when general resources are
// denied while narrower resource rules allow them (such as Plan's edit tools
// allowed only in the plan directory) or narrower deny rules carve out
// exceptions from an allow, and "allow" otherwise.
func (e *Evaluator) AccessSummary(action string) string {
	starEffect := Ask
	narrowDeny := false
	for _, layer := range e.layers {
		for i := range layer {
			rule := &layer[i]
			if !matchPattern(rule.Action, action, false) {
				continue
			}
			if rule.Resource == "*" {
				starEffect = rule.Effect
				narrowDeny = false
				continue
			}
			if starEffect == Allow && rule.Effect == Deny {
				narrowDeny = true
			}
		}
	}
	switch {
	case starEffect == Ask:
		return "ask"
	case starEffect == Deny || narrowDeny:
		return "partial"
	default:
		return "allow"
	}
}
