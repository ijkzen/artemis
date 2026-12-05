// Package fake is a programmable provider for tests.
//
// A test scripts one Step per Stream call. The zero Step is a one-text-chunk
// response, so a fake with no steps still answers. Every request is recorded
// for assertions.
package fake

import (
	"context"
	"io"
	"sync"

	"github.com/ijkzen/artemis/internal/provider"
)

// Step scripts one provider stream.
type Step struct {
	// Deltas are the text chunks, delivered in order.
	Deltas []string
	// Usage, when set, is delivered after the last delta.
	Usage *provider.Usage
	// ToolCalls, when set, are delivered after usage and before Finish.
	ToolCalls []provider.ToolCall
	// Finish is the finish reason. Empty means "stop".
	Finish string
	// Err, when set, fails Stream before any event.
	Err error
	// FailAfter, when positive, fails Next after that many deltas with Err.
	FailAfter int
	// Hold, when set, is called after the deltas and before the finish. It can
	// block until the read context is done to model a stalled provider.
	Hold func(ctx context.Context)
}

// Provider is a scripted provider. It is safe for concurrent use.
type Provider struct {
	// Route, when set, chooses the step for a request instead of consuming the
	// steps in call order. It is for tests whose sessions race for one
	// provider, such as a parent and its background child. The chosen step is
	// not consumed.
	Route func(req Request) int

	mu       sync.Mutex
	steps    []Step
	calls    int
	requests []provider.Request
}

// New returns a provider scripted with steps, in call order.
func New(steps ...Step) *Provider {
	return &Provider{steps: steps}
}

// Stream implements provider.Provider.
func (p *Provider) Stream(ctx context.Context, req Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	p.requests = append(p.requests, Request(req))
	step := Step{Deltas: []string{"fake response"}}
	if p.Route != nil {
		if index := p.Route(Request(req)); index >= 0 && index < len(p.steps) {
			step = p.steps[index]
		}
	} else if len(p.steps) > 0 {
		step, p.steps = p.steps[0], p.steps[1:]
	}
	p.mu.Unlock()

	if step.Err != nil && step.FailAfter == 0 {
		return nil, step.Err
	}
	return &stream{ctx: ctx, step: step}, nil
}

// Calls returns how many streams have been opened.
func (p *Provider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// Requests returns the requests opened so far, in order.
func (p *Provider) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

// Request is the provider request shape, re-exported so tests need one import.
type Request = provider.Request

// stream replays one Step.
type stream struct {
	ctx    context.Context
	step   Step
	next   int
	failed bool
	closed bool
}

func (s *stream) Next(ctx context.Context) (provider.Event, error) {
	if s.closed {
		return nil, io.EOF
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.failed {
		return nil, s.step.Err
	}
	if s.step.FailAfter > 0 && s.next >= s.step.FailAfter {
		s.failed = true
		return nil, s.step.Err
	}
	if s.next < len(s.step.Deltas) {
		text := s.step.Deltas[s.next]
		s.next++
		return &provider.TextDelta{Text: text}, nil
	}
	if s.step.Hold != nil {
		hold := s.step.Hold
		s.step.Hold = nil // hold once
		hold(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if s.step.Usage != nil {
		usage := s.step.Usage
		s.step.Usage = nil
		return usage, nil
	}
	if len(s.step.ToolCalls) > 0 {
		calls := s.step.ToolCalls
		s.step.ToolCalls = nil
		return &provider.ToolCalls{Calls: calls}, nil
	}
	reason := s.step.Finish
	if reason == "" {
		reason = "stop"
	}
	s.closed = true
	return &provider.Finish{Reason: reason}, nil
}

func (s *stream) Close() error {
	s.closed = true
	return nil
}
