// Package question is the pending-question broker: it holds model questions in
// memory, publishes them to live clients, and resolves the first reply.
//
// Pending questions never reach the durable log. The ordinary tool call and
// its result are the only durable trace; a crash, interrupt, or shutdown fails
// the blocked call instead of inventing an answer.
package question

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/protocol"
)

// Question and answer safety limits from the core-tool contract. Question
// and option counts are uncapped (OpenCode V2 parity, #19); field lengths
// and payload/answer byte budgets still bound every request.
const (
	// MaxHeaderRunes bounds a prompt's short label.
	MaxHeaderRunes = 30
	// MaxQuestionRunes bounds a prompt's question text.
	MaxQuestionRunes = 2000
	// MaxLabelRunes bounds one option's label.
	MaxLabelRunes = 60
	// MaxDescriptionRunes bounds one option's description.
	MaxDescriptionRunes = 200
	// MaxPayloadBytes bounds the whole question payload.
	MaxPayloadBytes = 32 << 10
	// MaxAnswerBytes bounds one question's answers together.
	MaxAnswerBytes = 8 << 10
	// MaxAnswers bounds how many values one question may carry.
	MaxAnswers = 20
	// MaxMessageRunes bounds a dismissed reply's optional note.
	MaxMessageRunes = 2000
)

// Broker errors, matched with errors.Is or errors.As.
var (
	// ErrNotPending reports a question ID that is not open in the session.
	ErrNotPending = errors.New("question: request is not pending")
	// ErrCancelled reports a question that ended without an answer. The
	// returned *CancelledError carries the reason.
	ErrCancelled = errors.New("question: request was cancelled")
)

// Cancellation reasons carried on question.cancelled.
const (
	CancelInterrupted = "interrupted"
	CancelShutdown    = "shutdown"
	CancelTimeout     = "timeout"
)

// LocalActor names the acting principal when the server has no device
// identity yet. Device attribution lands with pairing.
const LocalActor = "local"

// AlreadyRepliedError reports a second reply. It carries the winning reply so
// a losing client can apply it instead of inventing an answer.
type AlreadyRepliedError struct {
	Reply protocol.QuestionRepliedData
}

func (e *AlreadyRepliedError) Error() string {
	return fmt.Sprintf("question: request %s was already answered by %s", e.Reply.QuestionID, e.Reply.Actor)
}

// InvalidAnswersError reports a reply whose answers do not fit the questions.
type InvalidAnswersError struct {
	Message string
}

func (e *InvalidAnswersError) Error() string {
	return "question: invalid answers: " + e.Message
}

// DismissedError reports an explicit skip. The optional message is the user's
// note.
type DismissedError struct {
	Message string
}

func (e *DismissedError) Error() string {
	return "question: the user dismissed the question"
}

// CancelledError reports a question that ended without an answer.
type CancelledError struct {
	Reason string
}

func (e *CancelledError) Error() string {
	return "question: cancelled: " + e.Reason
}

// Is makes errors.Is(err, ErrCancelled) true.
func (e *CancelledError) Is(target error) bool {
	return target == ErrCancelled
}

// AskRequest describes one blocking question.
type AskRequest struct {
	SessionID   string
	WorkspaceID string
	ToolCallID  string
	MessageID   string
	Questions   []protocol.QuestionPromptData
}

// Publish delivers a transient event to live clients. It never stores.
type Publish func(eventType, sessionID, workspaceID string, data protocol.EventData)

// Options configures a broker.
type Options struct {
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// Publish emits transient events. Nil drops them, which is useful in unit
	// tests.
	Publish Publish
	// Now supplies timestamps. Nil uses time.Now.
	Now func() time.Time
	// Timeout bounds how long a question waits for a reply. Zero disables the
	// timeout, which is the default until configuration lands.
	Timeout time.Duration
}

// pending is one open question and, after resolution, the winning answer or
// the cancellation reason.
type pending struct {
	request   protocol.QuestionData
	done      chan struct{}
	resolved  bool
	reply     protocol.QuestionRepliedData
	cancelled bool
	reason    string
}

// maxResolved bounds how many resolved questions are kept for the
// already-replied answer. Pending questions themselves are memory-only.
const maxResolved = 512

// Broker holds pending questions in memory and resolves the first reply.
type Broker struct {
	opts Options
	log  *slog.Logger

	mu       sync.Mutex
	pending  map[string]*pending
	resolved []string
}

// NewBroker returns a broker. Callers create one per server.
func NewBroker(opts Options) *Broker {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Broker{
		opts:    opts,
		log:     opts.Logger,
		pending: map[string]*pending{},
	}
}

// Ask registers a question, publishes question.asked, and blocks until it is
// answered, dismissed, cancelled, or timed out. The returned reply is the
// winner; DismissedError and CancelledError report the other outcomes.
func (b *Broker) Ask(ctx context.Context, req AskRequest) (*protocol.QuestionRepliedData, error) {
	request := protocol.QuestionData{
		ID:          protocol.NewID(protocol.PrefixQuestion),
		SessionID:   req.SessionID,
		WorkspaceID: req.WorkspaceID,
		CallID:      req.ToolCallID,
		MessageID:   req.MessageID,
		Questions:   req.Questions,
		CreatedAt:   b.opts.Now().UnixMilli(),
	}
	p := &pending{request: request, done: make(chan struct{})}

	b.mu.Lock()
	b.pending[request.ID] = p
	b.mu.Unlock()

	b.publishAsked(p)
	b.log.Info("question.asked", "session", req.SessionID, "request", request.ID,
		"tool_call", req.ToolCallID, "questions", len(req.Questions))

	var timeout <-chan time.Time
	if b.opts.Timeout > 0 {
		timer := time.NewTimer(b.opts.Timeout)
		defer timer.Stop()
		timeout = timer.C
	}

	// cancel resolves the question as cancelled unless a reply won the race.
	cancel := func(reason string) (*protocol.QuestionRepliedData, error) {
		if b.finishCancel(p, reason) {
			b.publishCancelled(p, reason)
			return nil, &CancelledError{Reason: reason}
		}
		return b.outcome(p)
	}

	select {
	case <-p.done:
		return b.outcome(p)
	case <-ctx.Done():
		return cancel(CancelInterrupted)
	case <-timeout:
		return cancel(CancelTimeout)
	}
}

// outcome converts a resolved question into the caller's result.
func (b *Broker) outcome(p *pending) (*protocol.QuestionRepliedData, error) {
	b.mu.Lock()
	reply, cancelled, reason := p.reply, p.cancelled, p.reason
	b.mu.Unlock()
	if cancelled {
		return nil, &CancelledError{Reason: reason}
	}
	if reply.Dismissed {
		return nil, &DismissedError{Message: reply.Message}
	}
	return &reply, nil
}

// Pending returns the session's unresolved questions in creation order. The
// result is a deep copy, so a caller cannot mutate broker state.
func (b *Broker) Pending(sessionID string) []protocol.QuestionData {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.QuestionData, 0, len(b.pending))
	for _, p := range b.pending {
		if p.resolved || p.request.SessionID != sessionID {
			continue
		}
		request := p.request
		request.Questions = copyPrompts(p.request.Questions)
		out = append(out, request)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Reply resolves a pending question. The first valid reply wins; a later reply
// returns *AlreadyRepliedError with the winner. Invalid answers leave the
// request pending so the client can correct them.
func (b *Broker) Reply(ctx context.Context, sessionID, questionID string, answers [][]string, dismissed bool, message, actor string) (*protocol.QuestionRepliedData, error) {
	if actor == "" {
		actor = LocalActor
	}

	b.mu.Lock()
	p := b.pending[questionID]
	if p == nil || p.request.SessionID != sessionID {
		b.mu.Unlock()
		return nil, ErrNotPending
	}
	if p.resolved {
		if p.cancelled {
			// A cancelled question has no winner and accepts no reply.
			b.mu.Unlock()
			return nil, ErrNotPending
		}
		winner := p.reply
		b.mu.Unlock()
		return nil, &AlreadyRepliedError{Reply: winner}
	}

	normalized, err := normalizeAnswers(p.request.Questions, answers, message, dismissed)
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	reply := protocol.QuestionRepliedData{
		QuestionID: questionID,
		SessionID:  sessionID,
		Answers:    normalized,
		Dismissed:  dismissed,
		Message:    message,
		Actor:      actor,
		At:         b.opts.Now().UnixMilli(),
	}
	p.resolved, p.reply = true, reply
	b.noteResolvedLocked(questionID)
	b.mu.Unlock()

	// Publish question.replied before waking the tool via close(p.done): once
	// p.done closes, the tool goroutine immediately commits session.tool.success
	// and can otherwise enqueue it ahead of question.replied on a preemption.
	// p.resolved is already set under b.mu, so racing Reply/cancel paths never
	// touch p.done again.
	b.publishReplied(p, reply)
	close(p.done)
	b.log.Info("question.replied", "session", sessionID, "request", questionID,
		"dismissed", dismissed, "actor", actor)
	return &reply, nil
}

// CancelSession ends every pending question of one session without an answer.
// The reason is interrupted, shutdown, or timeout. It reports how many it
// cancelled.
func (b *Broker) CancelSession(sessionID, reason string) int {
	b.mu.Lock()
	var cancelled []*pending
	for _, p := range b.pending {
		if p.resolved || p.request.SessionID != sessionID {
			continue
		}
		p.resolved = true
		p.cancelled = true
		p.reason = reason
		b.noteResolvedLocked(p.request.ID)
		cancelled = append(cancelled, p)
	}
	b.mu.Unlock()

	for _, p := range cancelled {
		// Publish cancelled before waking Ask, matching Reply's ordering.
		b.publishCancelled(p, reason)
		close(p.done)
		b.log.Info("question.cancelled", "session", sessionID, "request", p.request.ID, "reason", reason)
	}
	return len(cancelled)
}

// finishCancel marks one question cancelled if it is still open. It reports
// whether it won the race against a reply.
func (b *Broker) finishCancel(p *pending, reason string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.resolved {
		return false
	}
	p.resolved = true
	p.cancelled = true
	p.reason = reason
	b.noteResolvedLocked(p.request.ID)
	close(p.done)
	return true
}

// noteResolvedLocked keeps the most recent winners for already-replied
// answers and prunes older ones.
func (b *Broker) noteResolvedLocked(id string) {
	b.resolved = append(b.resolved, id)
	for len(b.resolved) > maxResolved {
		oldest := b.resolved[0]
		b.resolved = b.resolved[1:]
		if old := b.pending[oldest]; old != nil && old.resolved {
			delete(b.pending, oldest)
		}
	}
}

// copyPrompts deep-copies a question payload, including its option slices.
func copyPrompts(prompts []protocol.QuestionPromptData) []protocol.QuestionPromptData {
	if prompts == nil {
		return nil
	}
	out := make([]protocol.QuestionPromptData, len(prompts))
	for i, prompt := range prompts {
		out[i] = prompt
		out[i].Options = append([]protocol.QuestionOptionData(nil), prompt.Options...)
	}
	return out
}

// normalizeAnswers pads a reply to the question count, drops blank values, and
// enforces the per-question and total bounds. A dismissed reply ignores its
// answers.
func normalizeAnswers(questions []protocol.QuestionPromptData, answers [][]string, message string, dismissed bool) ([][]string, error) {
	if utf8.RuneCountInString(message) > MaxMessageRunes {
		return nil, &InvalidAnswersError{Message: "message is longer than 2000 characters"}
	}
	if dismissed {
		return make([][]string, len(questions)), nil
	}
	if len(answers) > len(questions) {
		return nil, &InvalidAnswersError{Message: "more answers than questions"}
	}

	normalized := make([][]string, len(questions))
	total := 0
	for i, prompt := range questions {
		var given []string
		if i < len(answers) {
			given = answers[i]
		}
		if len(given) > MaxAnswers {
			return nil, &InvalidAnswersError{Message: fmt.Sprintf("question %d has more than %d answers", i+1, MaxAnswers)}
		}
		cleaned := make([]string, 0, len(given))
		size := 0
		for _, answer := range given {
			if strings.TrimSpace(answer) == "" {
				continue
			}
			if len(answer) > MaxAnswerBytes {
				return nil, &InvalidAnswersError{Message: fmt.Sprintf("question %d has an answer larger than 8 KiB", i+1)}
			}
			size += len(answer)
			cleaned = append(cleaned, answer)
		}
		if !prompt.Multiple && len(cleaned) > 1 {
			return nil, &InvalidAnswersError{Message: fmt.Sprintf("question %d accepts one answer", i+1)}
		}
		total += size
		normalized[i] = cleaned
	}
	if total > MaxPayloadBytes {
		return nil, &InvalidAnswersError{Message: "answers are larger than 32 KiB"}
	}
	return normalized, nil
}

func (b *Broker) publishAsked(p *pending) {
	if b.opts.Publish == nil {
		return
	}
	b.opts.Publish(protocol.EventQuestionAsked, p.request.SessionID, p.request.WorkspaceID,
		&protocol.QuestionAskedData{Question: p.request})
}

func (b *Broker) publishReplied(p *pending, reply protocol.QuestionRepliedData) {
	if b.opts.Publish == nil {
		return
	}
	b.opts.Publish(protocol.EventQuestionReplied, p.request.SessionID, p.request.WorkspaceID, &reply)
}

func (b *Broker) publishCancelled(p *pending, reason string) {
	if b.opts.Publish == nil {
		return
	}
	b.opts.Publish(protocol.EventQuestionCancelled, p.request.SessionID, p.request.WorkspaceID,
		&protocol.QuestionCancelledData{
			QuestionID: p.request.ID,
			SessionID:  p.request.SessionID,
			Reason:     reason,
			At:         b.opts.Now().UnixMilli(),
		})
}
