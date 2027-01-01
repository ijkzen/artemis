package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

const maxGenerateBytes = 1 << 20

// GenerateResult is the output of a transient GenerateSession call. Usage is
// the normalized usage/cost of the model call, or nil when a hook supplied the
// result without calling a model or the provider reported no usage.
type GenerateResult struct {
	Text  string
	Usage *protocol.UsageData
}

// GenerateSession generates text from the session's current context without
// mutating durable history, the inbox, or the execution state, following
// OpenCode's session/generate.ts (b020f10). It resolves the session's current
// agent profile and model, previews active conversation history, appends prompt
// as a trailing user message, and runs session.generate, model.request
// (kind: generate), and the HTTP/model hooks. A session.generate hook may set
// Result to skip the model call. Output defaults to the provider's own budget;
// a hook may set options.maxTokens. Tool calls a model emits are not executed.
func (r *Runtime) GenerateSession(ctx context.Context, sessionID, prompt string) (*GenerateResult, error) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	workspaceID := session.WorkspaceID

	var resolved *TurnContext
	if r.opts.SystemPrompt != nil {
		resolved, err = r.opts.SystemPrompt(ctx, TurnRequest{SessionID: sessionID, WorkspaceID: workspaceID})
		if err != nil {
			return nil, fmt.Errorf("agent: resolve generate context: %w", err)
		}
	}
	if resolved == nil {
		resolved = &TurnContext{}
	}
	model := resolved.Model
	if model == "" && r.opts.ModelForSession != nil {
		model = r.opts.ModelForSession(ctx, sessionID)
	}
	if model == "" {
		model = r.opts.Model
	}
	agentID := resolved.AgentID
	if agentID == "" {
		agentID = session.AgentID
	}
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}

	messages, _, err := r.providerRequest(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	request := provider.Request{
		Model:           model,
		WorkspaceID:     workspaceID,
		System:          resolved.System,
		Messages:        append(append([]provider.Message(nil), messages...), provider.Message{Role: provider.RoleUser, Text: prompt}),
		Tools:           r.toolDefinitionsFor(ctx, toolProfile{allow: resolved.Tools, deny: resolved.DenyTools}, workspaceID, sessionID, agentID, resolved.AgentRules, false, ""),
		MaxOutputTokens: 0,
		// Variant reasoning settings come from resolved.Model's #variant in
		// the provider registry, never a separate profile effort overlay.
		Options: provider.RequestOptions{},
	}

	ref := modelRef(request.Model)
	if r.opts.Hooks != nil && r.opts.Hooks.Has(hook.DomainSession, hook.HookGenerate, ref.ProviderID) {
		tools, originals := toolDefinitionsToHook(request.Tools)
		event := &hook.SessionGenerate{
			SessionContext: hook.SessionContext{
				SessionRequest: newSessionRequestEvent(sessionID, request.Model, request),
				Agent:          agentID,
				Tools:          tools,
			},
		}
		r.opts.Hooks.TriggerSessionGenerate(event)
		if event.Result != nil {
			return &GenerateResult{Text: *event.Result}, nil
		}
		applySessionContext(&event.SessionContext, &request, originals)
	}
	r.applyModelRequestHook(sessionID, agentID, hook.RequestKindGenerate, &request)

	stream, err := r.providerStream(ctx, sessionID, agentID, hook.RequestKindGenerate, request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()

	var text strings.Builder
	var rawUsage *provider.Usage
	for {
		readCtx := ctx
		cancel := func() {}
		if r.opts.InactivityTimeout > 0 {
			readCtx, cancel = context.WithTimeout(ctx, r.opts.InactivityTimeout)
		}
		event, nextErr := stream.Next(readCtx)
		timedOut := errors.Is(readCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		if nextErr != nil {
			switch {
			case ctx.Err() != nil:
				return nil, ctx.Err()
			case timedOut:
				return nil, errInactivity
			case errors.Is(nextErr, io.EOF):
				return nil, &provider.Error{
					Code: provider.CodeIncompleteStream, Message: "generate stream ended without finishing", Retryable: true,
				}
			default:
				return nil, nextErr
			}
		}
		switch typed := event.(type) {
		case *provider.TextDelta:
			text.WriteString(typed.Text)
			if text.Len() > maxGenerateBytes {
				return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "generation exceeded the maximum size"}
			}
		case *provider.Usage:
			copied := *typed
			rawUsage = &copied
		case *provider.Finish:
			return &GenerateResult{
				Text:  text.String(),
				Usage: r.normalizeUsage(context.WithoutCancel(ctx), workspaceID, model, rawUsage),
			}, nil
		}
	}
}
