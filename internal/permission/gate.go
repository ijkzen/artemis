package permission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/protocol"
)

// Gate errors, matched with errors.Is or errors.As.
var (
	// ErrNotPending reports a request ID that is not open in the session.
	ErrNotPending = errors.New("permission: request is not pending")
	// ErrCancelled reports a request ended without a reply because the
	// execution was interrupted or the server shut down.
	ErrCancelled = errors.New("permission: request was cancelled")
	// ErrPolicyDenied reports a hard-deny policy that blocks the call. It
	// never produces a request of its own.
	ErrPolicyDenied = errors.New("permission: blocked by configuration policy")
	// ErrDeniedByRule reports a configured rule deny.
	ErrDeniedByRule = errors.New("permission: blocked by a permission rule")
)

// RejectedError reports a user rejection, carrying the model-facing message.
type RejectedError struct {
	Message string
}

func (e *RejectedError) Error() string {
	if e.Message == "" {
		return "permission: the user rejected the tool call"
	}
	return "permission: rejected: " + e.Message
}

// AlreadyRepliedError reports a second reply. It carries the winning reply so
// the losing client can apply it instead of inventing a decision.
type AlreadyRepliedError struct {
	Reply protocol.PermissionRepliedData
}

func (e *AlreadyRepliedError) Error() string {
	return fmt.Sprintf("permission: request %s was already answered with %q by %s",
		e.Reply.RequestID, e.Reply.Decision, e.Reply.Actor)
}

// AlwaysNotAvailableError reports an "always" reply that cannot be saved
// because at least one asked resource has no deterministic pattern.
type AlwaysNotAvailableError struct {
	Resources []string
}

func (e *AlwaysNotAvailableError) Error() string {
	return fmt.Sprintf("permission: always is not available for %s", strings.Join(e.Resources, ", "))
}

// Decision is one reply choice.
type Decision string

// Reply decisions.
const (
	DecisionOnce   Decision = "once"
	DecisionAlways Decision = "always"
	DecisionReject Decision = "reject"
)

// Cancel reasons carried on permission.cancelled.
const (
	CancelInterrupted = "interrupted"
	CancelShutdown    = "shutdown"
)

// LocalActor names the acting principal when the server has no device
// identity yet. Device attribution lands with pairing.
const LocalActor = "local"

// Request is one tool call's permission check set.
type Request struct {
	SessionID   string
	WorkspaceID string
	ToolCallID  string
	Tool        string
	Checks      []Check
	// Required forces an ask even when rules or saved rules allow. A required
	// ask cannot use "always" and produces no saved rule, because it exists
	// for an action no deterministic approval can cover.
	Required bool
	// Message is an optional tool-supplied hint for the approval sheet.
	Message string
	// Metadata is tool-specific opaque JSON for the approval sheet.
	Metadata json.RawMessage
	// IncludeAll reports every check in the request, not only the asking ones.
	// OpenCode's shell permission request carries all parsed commands.
	IncludeAll bool
	// AgentRules is the session profile's agent-layer rules, applied after the
	// project layer for this request alone. The plan profile's `shell * ask`
	// rides here; nil keeps the server-wide configuration's agent layer.
	AgentRules []Rule
	// AgentID is the running agent profile. It is optional and rides the
	// permission.evaluate hook event.
	AgentID string
	// MessageID is the assistant message that emitted the tool call. It is
	// optional and becomes the hook event's source.messageID.
	MessageID string
}

// SavedRule is a durable allow rule loaded from storage.
type SavedRule struct {
	ID       string
	Action   string
	Resource string
}

// NewRule is one durable rule to create for an "always" reply.
type NewRule struct {
	Action   string
	Resource string
}

// Publish delivers a transient event to live clients. It never stores.
type Publish func(eventType, sessionID, workspaceID string, data protocol.EventData)

// Options configures a gate.
type Options struct {
	// Config supplies the rule layers and policies.
	Config Config
	// Logger receives security events. Nil means slog.Default.
	Logger *slog.Logger
	// Publish emits transient events. Nil drops them, which is useful in
	// unit tests.
	Publish Publish
	// ListRules loads the workspace's saved rules.
	ListRules func(ctx context.Context, workspaceID string) ([]SavedRule, error)
	// CreateRules stores an "always" reply's rules in one transaction. actor
	// names the principal that answered: a paired device ID or LocalActor.
	CreateRules func(ctx context.Context, workspaceID string, rules []NewRule, actor string) ([]SavedRule, error)
	// TouchRules updates the advisory last-used timestamp of saved rules.
	TouchRules func(ctx context.Context, ids []string) error
	// OnAlways observes an accepted "always" reply after its saved rules are
	// written. The MCP client uses it to re-pin a tool definition the user
	// just approved; a nil hook does nothing.
	OnAlways func(ctx context.Context, workspaceID string, checks []Check)
	// Hooks receives permission.evaluate events after rule evaluation. Nil
	// runs no hook.
	Hooks *hook.Registry
	// Now supplies timestamps. Nil uses time.Now.
	Now func() time.Time
}

// ask is one check that must be decided by a user.
type ask struct {
	check    Check
	reason   Reason
	patterns []string
	message  string
}

// Gate evaluates checks, holds pending asks in memory, and resolves the first
// reply.
type Gate struct {
	eval *Evaluator
	opts Options
	log  *slog.Logger

	mu       sync.Mutex
	pending  map[string]*pending
	resolved []string
}

// pending is one open or recently resolved request.
type pending struct {
	request  protocol.PermissionRequestData
	req      Request
	asks     []ask
	required bool
	done     chan struct{}
	resolved bool
	reply    protocol.PermissionRepliedData
	// cancelled marks a request that ended without a winning reply.
	cancelled  bool
	cancelKind string
	// policyDenied marks a reply refused by a hard-deny policy.
	policyDenied bool
}

// maxResolved bounds how many resolved requests are kept for the
// already-replied answer. Pending asks themselves are memory-only.
const maxResolved = 512

// NewGate returns a gate. Callers must call it once per server.
func NewGate(opts Options) *Gate {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Gate{
		eval:    NewEvaluator(opts.Config),
		opts:    opts,
		log:     opts.Logger,
		pending: map[string]*pending{},
	}
}

// Authorize evaluates the request and returns nil when every check allows the
// call. It blocks while an ask waits for a reply, an interrupt, or shutdown.
func (g *Gate) Authorize(ctx context.Context, req Request) error {
	asks, err := g.decide(ctx, req)
	if err != nil {
		return err
	}
	if len(asks) == 0 {
		return nil
	}

	p := g.addPending(req, asks)
	g.publishAsked(p)
	g.log.Info("security event",
		"event", "permission.asked",
		"session", req.SessionID,
		"workspace", req.WorkspaceID,
		"tool_call", req.ToolCallID,
		"tool", req.Tool,
		"request", p.request.ID,
		"reason", p.request.Reason,
		"required", p.request.Required,
		"resources", len(p.request.Resources),
	)

	select {
	case <-p.done:
		return g.outcome(p)
	case <-ctx.Done():
		if g.finishCancel(p, CancelInterrupted) {
			g.publishCancelled(p)
			return ErrCancelled
		}
		return g.outcome(p)
	}
}

// decide evaluates every check and returns the ones that must ask.
func (g *Gate) decide(ctx context.Context, req Request) ([]ask, error) {
	var saved []SavedRule
	if g.opts.ListRules != nil && req.WorkspaceID != "" {
		rules, err := g.opts.ListRules(ctx, req.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("permission: load saved rules: %w", err)
		}
		saved = rules
	}

	var touched []string
	// The session profile's agent rules ride the request; with them the
	// checks evaluate over one extra layer, so plan's `shell * ask` gates a
	// plan session even though the server-wide configuration allows shell.
	eval := g.eval.WithAgentRules(req.AgentRules)
	decisions := make([]hookDecision, 0, len(req.Checks))
	for _, check := range req.Checks {
		if g.eval.PolicyDenies(check.Action, check.Resource, check.FoldCase) {
			g.log.Info("security event",
				"event", "policy.denied",
				"session", req.SessionID,
				"workspace", req.WorkspaceID,
				"tool_call", req.ToolCallID,
				"tool", req.Tool,
				"action", check.Action,
				"resource", check.Resource,
			)
			return nil, ErrPolicyDenied
		}

		evaluation := eval.EvaluateCheck(check)
		effect, reason := evaluation.Effect, evaluation.Reason

		if effect == Deny {
			g.log.Info("security event",
				"event", "permission.denied",
				"session", req.SessionID,
				"workspace", req.WorkspaceID,
				"tool_call", req.ToolCallID,
				"tool", req.Tool,
				"action", check.Action,
				"resource", check.Resource,
			)
			return nil, fmt.Errorf("%w: %s %s", ErrDeniedByRule, check.Action, check.Resource)
		}
		savedRule := ""
		if !check.IgnoreSaved {
			if rule, ok := matchSavedRule(saved, check); ok {
				effect, reason = Allow, ReasonRule
				savedRule = rule.ID
			}
		}
		if req.Required {
			// Required forces an ask even after a rule or saved rule allowed
			// the resource. A rule deny above still wins.
			effect, reason = Ask, ReasonRequired
			savedRule = ""
		}
		if savedRule != "" {
			touched = append(touched, savedRule)
		}
		switch check.ReasonHint {
		case ReasonExternalDirectory:
			reason = ReasonExternalDirectory
		case ReasonUnanalyzable:
			reason = ReasonUnanalyzable
		case ReasonMCPTool:
			reason = ReasonMCPTool
		case ReasonMCPChanged:
			// The runtime marks a changed MCP definition required, so the
			// request says why re-approval is needed rather than the generic
			// required text.
			reason = ReasonMCPChanged
		}
		var patterns []string
		if !req.Required {
			patterns = savedPatterns(check)
		}
		decisions = append(decisions, hookDecision{
			check: check, effect: effect, reason: reason, patterns: patterns,
		})
	}

	decisions, err := g.applyEvaluateHooks(req, decisions)
	if err != nil {
		return nil, err
	}
	asks := make([]ask, 0, len(decisions))
	for _, planned := range decisions {
		if planned.effect != Ask {
			continue
		}
		asks = append(asks, ask{
			check: planned.check, reason: planned.reason, patterns: planned.patterns, message: planned.message,
		})
	}

	if len(touched) > 0 && g.opts.TouchRules != nil {
		if err := g.opts.TouchRules(ctx, touched); err != nil {
			g.log.Warn("permission: touch saved rules", "error", err)
		}
	}
	return asks, nil
}

// addPending registers a request and returns it ready to wait on.
func (g *Gate) addPending(req Request, asks []ask) *pending {
	resources := make([]protocol.PermissionResourceData, len(asks))
	reason := primaryReason(asks, req.Required)
	for i, planned := range asks {
		resources[i] = protocol.PermissionResourceData{
			Action:   planned.check.Action,
			Resource: planned.check.Resource,
			Effect:   string(Ask),
			Patterns: planned.patterns,
		}
	}
	if req.IncludeAll {
		// OpenCode's request carries every parsed resource, including the ones
		// a rule already allowed. The whole save list stays visible so an
		// "always" reply can cover it.
		resources = resources[:0]
		for _, check := range req.Checks {
			effect := Allow
			var patterns []string
			for _, planned := range asks {
				if planned.check.Action == check.Action && planned.check.Resource == check.Resource {
					effect = Ask
					break
				}
			}
			if !req.Required {
				patterns = savedPatterns(check)
			}
			resources = append(resources, protocol.PermissionResourceData{
				Action:   check.Action,
				Resource: check.Resource,
				Effect:   string(effect),
				Patterns: patterns,
			})
		}
	}
	now := g.opts.Now().UnixMilli()
	message := req.Message
	for _, planned := range asks {
		if planned.message != "" {
			message = planned.message
			break
		}
	}
	request := protocol.PermissionRequestData{
		ID:          protocol.NewID(protocol.PrefixPermission),
		SessionID:   req.SessionID,
		WorkspaceID: req.WorkspaceID,
		ToolCallID:  req.ToolCallID,
		Tool:        req.Tool,
		Action:      asks[0].check.Action,
		Resources:   resources,
		Required:    req.Required,
		Reason:      string(reason),
		Message:     message,
		Metadata:    req.Metadata,
		CreatedAt:   now,
	}
	p := &pending{
		request:  request,
		req:      req,
		asks:     asks,
		required: req.Required,
		done:     make(chan struct{}),
	}
	g.mu.Lock()
	g.pending[request.ID] = p
	g.mu.Unlock()
	return p
}

// primaryReason picks the request's single reason. An unanalyzable program
// wins: the request is also required, so the flag still explains why nothing
// can be saved. A changed MCP definition comes next, because the banner is the
// point of that ask. Otherwise required wins, then the most specific ask: an
// external directory or a sensitive file, an MCP tool, then a configured rule,
// otherwise the default.
func primaryReason(asks []ask, required bool) Reason {
	for _, planned := range asks {
		if planned.reason == ReasonUnanalyzable {
			return ReasonUnanalyzable
		}
	}
	for _, planned := range asks {
		if planned.reason == ReasonMCPChanged {
			return ReasonMCPChanged
		}
	}
	if required {
		return ReasonRequired
	}
	best := ReasonDefault
	rank := map[Reason]int{
		ReasonDefault:           0,
		ReasonRule:              1,
		ReasonMCPTool:           2,
		ReasonSensitiveFile:     3,
		ReasonExternalDirectory: 4,
	}
	for _, planned := range asks {
		if rank[planned.reason] > rank[best] {
			best = planned.reason
		}
	}
	return best
}

// outcome converts a resolved request into the caller's result.
func (g *Gate) outcome(p *pending) error {
	if p.cancelled {
		return ErrCancelled
	}
	if p.reply.Decision != string(DecisionReject) {
		return nil
	}
	if p.policyDenied {
		return ErrPolicyDenied
	}
	return &RejectedError{Message: p.reply.Message}
}

// Denied reports whether policy or configured rules deny action on resource
// under the given agent rules. It never consults saved allows and never asks,
// so tool descriptions can omit denied resources without side effects.
func (g *Gate) Denied(action, resource string, agentRules []Rule) bool {
	if g.eval.PolicyDenies(action, resource, false) {
		return true
	}
	return g.eval.WithAgentRules(agentRules).Evaluate(action, []string{resource}, false).Effect == Deny
}

// Pending returns the session's unresolved requests in creation order.
func (g *Gate) Pending(sessionID string) []protocol.PermissionRequestData {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []protocol.PermissionRequestData
	for _, p := range g.pending {
		if p.resolved || p.request.SessionID != sessionID {
			continue
		}
		out = append(out, p.request)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Reply resolves a pending request. The first valid reply wins; a later reply
// returns *AlreadyRepliedError with the winner.
func (g *Gate) Reply(ctx context.Context, sessionID, requestID string, decision Decision, message, actor string) (*protocol.PermissionRepliedData, error) {
	if actor == "" {
		actor = LocalActor
	}
	switch decision {
	case DecisionOnce, DecisionAlways, DecisionReject:
	default:
		return nil, fmt.Errorf("permission: unknown decision %q", decision)
	}

	g.mu.Lock()
	p := g.pending[requestID]
	if p == nil || p.request.SessionID != sessionID {
		g.mu.Unlock()
		return nil, ErrNotPending
	}
	if p.resolved {
		if p.cancelled {
			// A cancelled request has no winner, so there is nothing to
			// report and nothing to answer.
			g.mu.Unlock()
			return nil, ErrNotPending
		}
		winner := p.reply
		g.mu.Unlock()
		return nil, &AlreadyRepliedError{Reply: winner}
	}

	reply := protocol.PermissionRepliedData{
		RequestID: requestID,
		SessionID: sessionID,
		Decision:  string(decision),
		Message:   message,
		Actor:     actor,
		At:        g.opts.Now().UnixMilli(),
	}

	if decision != DecisionReject {
		if g.replyPolicyDenied(p) {
			reply.Decision = string(DecisionReject)
			reply.Message = "Blocked by configuration policy"
			p.resolved, p.policyDenied, p.reply = true, true, reply
			g.noteResolvedLocked(requestID)
			close(p.done)
			g.mu.Unlock()
			g.publishReplied(p)
			g.log.Info("security event", "event", "permission.replied",
				"request", requestID, "session", sessionID, "decision", reply.Decision,
				"actor", actor, "policy_denied", true)
			return nil, ErrPolicyDenied
		}
	}

	if decision == DecisionAlways {
		if p.required {
			g.mu.Unlock()
			return nil, &AlwaysNotAvailableError{Resources: unpatternedResources(p.asks)}
		}
		// OpenCode saves the request's whole `save` list, including patterns
		// for resources a rule already allowed. A resource without a pattern
		// contributes nothing instead of refusing the reply.
		var rules []NewRule
		for _, check := range p.req.Checks {
			for _, pattern := range savedPatterns(check) {
				rules = append(rules, NewRule{Action: check.Action, Resource: pattern})
			}
		}
		if len(rules) > 0 && g.opts.CreateRules != nil {
			// The request stays pending if the durable write fails, so the
			// client can retry the reply instead of losing the decision.
			saved, err := g.opts.CreateRules(ctx, p.request.WorkspaceID, rules, actor)
			if err != nil {
				g.mu.Unlock()
				return nil, fmt.Errorf("permission: save rules: %w", err)
			}
			for _, rule := range saved {
				reply.SavedRules = append(reply.SavedRules, rule.ID)
			}
			g.log.Info("security event", "event", "saved_rule.created",
				"request", requestID, "session", sessionID, "workspace", p.request.WorkspaceID,
				"rules", len(saved), "actor", actor)
		}
	}

	p.resolved, p.reply = true, reply
	g.noteResolvedLocked(requestID)
	close(p.done)
	g.mu.Unlock()

	if decision == DecisionAlways && g.opts.OnAlways != nil {
		// The hook runs after the durable rules are written, outside the
		// gate's lock, so a slow pin write cannot block another decision.
		checks := make([]Check, 0, len(p.asks))
		for _, planned := range p.asks {
			checks = append(checks, planned.check)
		}
		g.opts.OnAlways(ctx, p.request.WorkspaceID, checks)
	}

	g.publishReplied(p)
	g.log.Info("security event", "event", "permission.replied",
		"request", requestID,
		"session", sessionID,
		"decision", reply.Decision,
		"actor", actor,
		"saved_rules", len(reply.SavedRules),
	)
	switch decision {
	case DecisionAlways:
		g.resolvePendingAfterAlways(ctx, sessionID, actor)
	case DecisionReject:
		g.rejectPendingSession(sessionID, message, actor)
	}
	return &reply, nil
}

// resolvePendingAfterAlways re-evaluates the session's other open requests
// after the new rules are durable, and resolves those that now allow. This is
// OpenCode's "always" behavior.
func (g *Gate) resolvePendingAfterAlways(ctx context.Context, sessionID, actor string) {
	g.mu.Lock()
	others := make([]*pending, 0, len(g.pending))
	for _, p := range g.pending {
		if !p.resolved && p.request.SessionID == sessionID {
			others = append(others, p)
		}
	}
	g.mu.Unlock()

	for _, other := range others {
		asks, err := g.decide(ctx, other.req)
		if err != nil || len(asks) > 0 {
			continue
		}
		g.mu.Lock()
		if other.resolved {
			g.mu.Unlock()
			continue
		}
		other.resolved = true
		other.reply = protocol.PermissionRepliedData{
			RequestID: other.request.ID,
			SessionID: sessionID,
			Decision:  string(DecisionAlways),
			Actor:     actor,
			At:        g.opts.Now().UnixMilli(),
		}
		g.noteResolvedLocked(other.request.ID)
		close(other.done)
		g.mu.Unlock()
		g.publishReplied(other)
	}
}

// rejectPendingSession rejects the session's other open requests with the
// same feedback, matching OpenCode's reject reply.
func (g *Gate) rejectPendingSession(sessionID, message, actor string) {
	g.mu.Lock()
	var rejected []*pending
	now := g.opts.Now().UnixMilli()
	for _, p := range g.pending {
		if p.resolved || p.request.SessionID != sessionID {
			continue
		}
		p.resolved = true
		p.reply = protocol.PermissionRepliedData{
			RequestID: p.request.ID,
			SessionID: sessionID,
			Decision:  string(DecisionReject),
			Message:   message,
			Actor:     actor,
			At:        now,
		}
		g.noteResolvedLocked(p.request.ID)
		close(p.done)
		rejected = append(rejected, p)
	}
	g.mu.Unlock()
	for _, p := range rejected {
		g.publishReplied(p)
	}
}

// CancelSession ends every pending request of one session without a reply.
// The reason is interrupted or shutdown. It reports how many it cancelled.
func (g *Gate) CancelSession(sessionID, reason string) int {
	g.mu.Lock()
	var cancelled []*pending
	for _, p := range g.pending {
		if p.resolved || p.request.SessionID != sessionID {
			continue
		}
		p.resolved = true
		p.cancelled = true
		p.cancelKind = reason
		g.noteResolvedLocked(p.request.ID)
		close(p.done)
		cancelled = append(cancelled, p)
	}
	g.mu.Unlock()

	for _, p := range cancelled {
		g.publishCancelled(p)
		g.log.Info("security event", "event", "permission.cancelled",
			"request", p.request.ID, "session", sessionID, "reason", reason)
	}
	return len(cancelled)
}

// finishCancel marks one request cancelled if it is still open. It reports
// whether it won the race against a reply.
func (g *Gate) finishCancel(p *pending, reason string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p.resolved {
		return false
	}
	p.resolved = true
	p.cancelled = true
	p.cancelKind = reason
	g.noteResolvedLocked(p.request.ID)
	close(p.done)
	return true
}

// replyPolicyDenied re-evaluates policies at reply time, so a reloaded policy
// cannot be approved after the fact.
func (g *Gate) replyPolicyDenied(p *pending) bool {
	for _, planned := range p.asks {
		if g.eval.PolicyDenies(planned.check.Action, planned.check.Resource, planned.check.FoldCase) {
			return true
		}
	}
	return false
}

// noteResolvedLocked keeps the most recent winners for already-replied
// answers and prunes older ones.
func (g *Gate) noteResolvedLocked(id string) {
	g.resolved = append(g.resolved, id)
	for len(g.resolved) > maxResolved {
		oldest := g.resolved[0]
		g.resolved = g.resolved[1:]
		if old := g.pending[oldest]; old != nil && old.resolved {
			delete(g.pending, oldest)
		}
	}
}

func (g *Gate) publishAsked(p *pending) {
	if g.opts.Publish == nil {
		return
	}
	g.opts.Publish(protocol.EventPermissionAsked, p.request.SessionID, p.request.WorkspaceID,
		&protocol.PermissionAskedData{Request: p.request})
}

func (g *Gate) publishReplied(p *pending) {
	if g.opts.Publish == nil {
		return
	}
	g.opts.Publish(protocol.EventPermissionReplied, p.request.SessionID, p.request.WorkspaceID,
		&protocol.PermissionRepliedData{
			RequestID:  p.reply.RequestID,
			SessionID:  p.reply.SessionID,
			Decision:   p.reply.Decision,
			Message:    p.reply.Message,
			Actor:      p.reply.Actor,
			At:         p.reply.At,
			SavedRules: p.reply.SavedRules,
		})
}

func (g *Gate) publishCancelled(p *pending) {
	if g.opts.Publish == nil {
		return
	}
	g.opts.Publish(protocol.EventPermissionCancelled, p.request.SessionID, p.request.WorkspaceID,
		&protocol.PermissionCancelledData{
			RequestID: p.request.ID,
			SessionID: p.request.SessionID,
			Reason:    p.cancelKind,
			At:        g.opts.Now().UnixMilli(),
		})
}

// matchSavedRule returns the last saved rule that allows the check.
func matchSavedRule(rules []SavedRule, check Check) (SavedRule, bool) {
	candidates := check.candidates()
	var winner SavedRule
	found := false
	for _, rule := range rules {
		candidate := Rule{Action: rule.Action, Resource: rule.Resource, Effect: Allow}
		if candidate.Matches(check.Action, candidates, check.FoldCase) {
			winner, found = rule, true
		}
	}
	return winner, found
}

// savedPatterns derives the deterministic rule resources for an "always"
// reply. A tool that knows the command grammar supplies its own patterns;
// unknown tools and unanalyzable resources never produce one.
func savedPatterns(check Check) []string {
	if check.NoSavedPattern || check.ReasonHint == ReasonUnanalyzable {
		return nil
	}
	if len(check.SavedPatterns) > 0 {
		return append([]string(nil), check.SavedPatterns...)
	}
	switch check.Action {
	case ActionRead, ActionEdit, ActionExternalDirectory, ActionSubagent, ActionSkill:
		if check.Resource == "" {
			return nil
		}
		return []string{check.Resource}
	case ActionQuestion, ActionTodo:
		return []string{"*"}
	default:
		// Shell patterns are supplied by the scanner; without them "always"
		// is unavailable.
		return nil
	}
}

// unpatternedResources names the asked resources without a deterministic
// pattern for the 409 payload.
func unpatternedResources(asks []ask) []string {
	var out []string
	for _, planned := range asks {
		if len(planned.patterns) == 0 {
			out = append(out, planned.check.Action+":"+planned.check.Resource)
		}
	}
	if len(out) == 0 {
		out = append(out, "required")
	}
	return out
}
