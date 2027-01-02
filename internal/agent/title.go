package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	maxTitleBytes = 4096
	maxTitleRunes = 256
	// Title budget leaves modest headroom above 256 tokens for short reasoning
	// before the title text (paired with low reasoning effort below), while
	// staying below 1024 so external side-call proxies do not treat it as a main
	// turn and grant a huge thinking/output budget.
	titleOutputLimit   = 768
	maxTitleInputRunes = 1200
)

// scheduleTitle starts one background naming request for an untitled root
// session. Generation is deliberately outside the execution: a slow or failed
// title request never delays or fails the conversation.
func (r *Runtime) scheduleTitle(sessionID, workspaceID string) {
	if r.opts.TitleContext == nil {
		return
	}
	session, err := r.store.GetSession(r.ctx, sessionID)
	if err != nil || session.Title != "" || session.ParentID != "" {
		return
	}

	r.mu.Lock()
	if r.closed || r.titling[sessionID] {
		r.mu.Unlock()
		return
	}
	r.titling[sessionID] = true
	ctx := r.ctx
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.titling, sessionID)
			r.mu.Unlock()
		}()
		if err := r.generateTitle(ctx, sessionID, workspaceID); err != nil &&
			ctx.Err() == nil && !errors.Is(err, state.ErrNotFound) {
			r.log.Warn("agent: generate session title", "session", sessionID, "error", err)
		}
	}()
}

func (r *Runtime) generateTitle(ctx context.Context, sessionID, workspaceID string) error {
	resolved, err := r.opts.TitleContext(ctx, sessionID, workspaceID)
	if err != nil {
		return err
	}
	if resolved == nil {
		resolved = &TurnContext{}
	}
	input, err := r.titleInput(ctx, sessionID)
	if err != nil {
		return err
	}
	model := resolved.Model
	if model == "" {
		model = r.opts.Model
	}
	request := provider.Request{
		Model:       model,
		WorkspaceID: workspaceID,
		System:      resolved.System,
		Messages: []provider.Message{
			{Role: provider.RoleUser, Text: input},
		},
		MaxOutputTokens: titleOutputLimit,
		Options:         provider.RequestOptions{ReasoningEffort: "low"},
	}
	if r.opts.Hooks != nil {
		ref := modelRef(model)
		if r.opts.Hooks.Has(hook.DomainSession, hook.HookTitle, ref.ProviderID) {
			event := &hook.SessionTitle{
				SessionRequest: newSessionRequestEvent(sessionID, model, request),
			}
			r.opts.Hooks.TriggerSessionTitle(event)
			if event.Result != nil {
				return r.setSessionTitle(ctx, sessionID, normalizeTitle(*event.Result))
			}
			applySessionRequest(&event.SessionRequest, &request)
		}
	}
	r.applyModelRequestHook(sessionID, resolved.AgentID, hook.RequestKindTitle, &request)
	stream, err := r.providerStream(ctx, sessionID, resolved.AgentID, hook.RequestKindTitle, request)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()

	var text strings.Builder
	for {
		readCtx, cancel := context.WithTimeout(ctx, r.opts.InactivityTimeout)
		event, nextErr := stream.Next(readCtx)
		timedOut := errors.Is(readCtx.Err(), context.DeadlineExceeded)
		cancel()
		if nextErr != nil {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case timedOut:
				return errInactivity
			case errors.Is(nextErr, io.EOF):
				return fmt.Errorf("agent: title stream ended without finishing")
			default:
				return nextErr
			}
		}
		switch event := event.(type) {
		case *provider.TextDelta:
			text.WriteString(event.Text)
			if text.Len() > maxTitleBytes {
				return fmt.Errorf("agent: session title exceeds %d bytes", maxTitleBytes)
			}
		case *provider.Finish:
			title := normalizeTitle(text.String())
			if title == "" {
				return fmt.Errorf("agent: title stream returned empty text (finish reason %q)", event.Reason)
			}
			return r.setSessionTitle(ctx, sessionID, title)
		}
	}
}

// titleInput returns the first ordinary user prompt as bounded single-line
// source material. Sending the raw conversation ends on an assistant reply,
// which Anthropic-compatible endpoints treat as prefill to continue rather
// than a request to name the session.
func (r *Runtime) titleInput(ctx context.Context, sessionID string) (string, error) {
	messages, err := r.store.ListMessages(ctx, sessionID)
	if err != nil {
		return "", err
	}
	notices, err := r.store.MessageNotices(ctx, sessionID)
	if err != nil {
		return "", err
	}
	for _, message := range messages {
		if message.Role != protocol.MessageRoleUser || message.Status != protocol.MessageStatusComplete ||
			notices[message.ID] == string(protocol.MessageNoticeSynthetic) ||
			notices[message.ID] == string(protocol.MessageNoticeInterrupt) ||
			notices[message.ID] == string(protocol.MessageNoticeJobNotification) ||
			notices[message.ID] == string(protocol.MessageNoticeSubagentNotification) {
			continue
		}
		text := strings.Join(strings.Fields(message.Text), " ")
		if text == "" {
			continue
		}
		runes := []rune(text)
		if len(runes) > maxTitleInputRunes {
			text = string(runes[:maxTitleInputRunes])
		}
		return text, nil
	}
	return "", fmt.Errorf("agent: session %s has no user prompt for a title", sessionID)
}

// setSessionTitle renames an untitled session to title. An empty title or a
// session that already has one is left alone.
func (r *Runtime) setSessionTitle(ctx context.Context, sessionID, title string) error {
	if title == "" {
		return nil
	}
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.Title != "" {
		return nil
	}
	_, err = r.store.RenameSession(ctx, sessionID, title)
	return err
}

func normalizeTitle(text string) string {
	title := strings.Join(strings.Fields(text), " ")
	runes := []rune(title)
	if len(runes) > maxTitleRunes {
		title = string(runes[:maxTitleRunes])
	}
	return title
}
