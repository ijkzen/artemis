package agent

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	// DefaultDeltaBatchMaxBytes matches ZCode's continuous chunk max chars/bytes
	// trigger (4096) so large token chunks flush immediately rather than waiting.
	DefaultDeltaBatchMaxBytes = 4096
	// DefaultDeltaBatchMaxEvents matches ZCode's 128 raw-delta count trigger so
	// tiny-token bursts never accumulate unboundedly between time flushes.
	DefaultDeltaBatchMaxEvents = 128
	// DefaultDeltaBatchWindow is confirmed by the RuntimeDeltaFanout parameter
	// sweep recorded in ADR-0035 and agent-runtime-review.md §8.5.
	DefaultDeltaBatchWindow = 30 * time.Millisecond
)

type deltaBatchPart struct {
	reasoning bool
	data      []byte // append-buffered for amortized O(1) accumulation
}

// deltaBatcher coalesces live-streaming text and reasoning deltas per message
// stream (one batcher per readStream call) so broker locks, JSON marshals,
// transient events, SSE frames and client reducers are emitted per batch rather
// than per token. It NEVER touches durable text accumulation (text/reasoning
// accumulators stay inline in readStream) and NEVER touches tool/control
// events. Lifecycle is strictly one worker goroutine for the lifetime of one
// readStream call; close() joins the worker after its final flush, so every
// buffered delta is published to subscribers before readStream returns (and
// therefore before message.completed can be committed/published).
type deltaBatcher struct {
	rt        *Runtime
	sessionID string
	workspace string
	messageID string
	maxBytes  int
	maxEvents int
	window    time.Duration

	mu       sync.Mutex // protects parts, bytes, rawCount, closed, forceFlag
	flushMu  sync.Mutex // serializes whole swap+publish operations so order never inverts
	parts    []deltaBatchPart
	bytes    int
	rawCount int
	closed   bool

	wakeCh    chan struct{} // cap 1: buffer became non-empty or force threshold hit
	forceFlag bool          // under mu
	stopCh    chan struct{}
	doneCh    chan struct{}

	closeOnce sync.Once
}

func newDeltaBatcher(r *Runtime, sessionID, workspaceID, messageID string, window time.Duration, maxBytes, maxEvents int) *deltaBatcher {
	if maxBytes <= 0 {
		maxBytes = DefaultDeltaBatchMaxBytes
	}
	if maxEvents <= 0 {
		maxEvents = DefaultDeltaBatchMaxEvents
	}
	c := &deltaBatcher{
		rt: r, sessionID: sessionID, workspace: workspaceID, messageID: messageID,
		maxBytes: maxBytes, maxEvents: maxEvents, window: window,
		wakeCh: make(chan struct{}, 1), stopCh: make(chan struct{}), doneCh: make(chan struct{}),
	}
	go c.run()
	return c
}

func (c *deltaBatcher) add(reasoning bool, text string) {
	if text == "" {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	wasEmpty := len(c.parts) == 0
	if n := len(c.parts); n > 0 && c.parts[n-1].reasoning == reasoning {
		c.parts[n-1].data = append(c.parts[n-1].data, text...)
	} else {
		c.parts = append(c.parts, deltaBatchPart{reasoning: reasoning, data: append([]byte(nil), text...)})
	}
	c.bytes += len(text)
	c.rawCount++
	needForce := c.bytes >= c.maxBytes || c.rawCount >= c.maxEvents
	if needForce {
		c.forceFlag = true
	}
	signal := needForce || wasEmpty
	c.mu.Unlock()

	// Signal only when buffer went from empty to non-empty (need trailing timer
	// armed/checked) or threshold forces flush — never on every token mid-batch.
	// wakeCh is cap-1 buffered so a signal sent before worker enters select is
	// never lost. Worker re-reads len(c.parts) under mu before deciding to arm.
	if signal {
		select {
		case c.wakeCh <- struct{}{}:
		default:
		}
	}
}

// flush swaps pending parts under mu and publishes them outside mu while
// holding flushMu (so concurrent timer/threshold flushes and synchronous
// boundary flushes never publish out of order).
func (c *deltaBatcher) flush() {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	c.mu.Lock()
	if len(c.parts) == 0 {
		c.mu.Unlock()
		return
	}
	parts := c.parts
	c.parts = make([]deltaBatchPart, 0, 32)
	c.bytes = 0
	c.rawCount = 0
	c.mu.Unlock()

	events := make([]state.Event, 0, len(parts))
	for _, p := range parts {
		s := string(p.data)
		if s == "" {
			continue
		}
		if p.reasoning {
			c.rt.appendStreamingReasoning(c.sessionID, c.messageID, s)
			raw, err := json.Marshal(protocol.MessageReasoningDeltaData{MessageID: c.messageID, Text: s})
			if err != nil {
				continue
			}
			events = append(events, state.NewTransientEvent(protocol.EventMessageReasoning, c.sessionID, c.workspace, protocol.EventVersion1, raw))
		} else {
			c.rt.appendStreamingText(c.sessionID, c.messageID, s)
			raw, err := json.Marshal(protocol.MessageDeltaData{MessageID: c.messageID, Text: s})
			if err != nil {
				continue
			}
			events = append(events, state.NewTransientEvent(protocol.EventMessageDelta, c.sessionID, c.workspace, protocol.EventVersion1, raw))
		}
	}
	// Single variadic PublishTransient call: ONE broker lock acquisition and
	// ordered batch enqueue per flush instead of one per delta.
	c.rt.store.PublishTransient(events...)
}

// flushSync is called by readStream before durable/non-coalescible boundaries
// (e.g. ToolCalls starting tools) so held text deltas precede tool events.
func (c *deltaBatcher) flushSync() {
	c.flush()
}

func stopAndDrainTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

// run is the ONLY goroutine that creates/resets/stops the timer (no timer.Reset
// races with add). Implements trailing-edge semantics: timer starts on first
// pending chunk; when it fires it flushes and re-arms only if more chunks arrived
// during the flush; size/count thresholds force immediate flush and restart the
// trailing window.
func (c *deltaBatcher) run() {
	defer close(c.doneCh)
	timer := time.NewTimer(c.window)
	stopAndDrainTimer(timer)
	defer timer.Stop()
	var timerC <-chan time.Time

	arm := func() {
		stopAndDrainTimer(timer)
		timer.Reset(c.window)
		timerC = timer.C
	}
	disarm := func() {
		stopAndDrainTimer(timer)
		timerC = nil
	}

	for {
		// Fast-priority stop check so close() never waits an extra window.
		select {
		case <-c.stopCh:
			c.flush()
			return
		default:
		}

		select {
		case <-c.stopCh:
			c.flush()
			return
		case <-timerC:
			c.flush()
			c.mu.Lock()
			hasMore := len(c.parts) > 0 && !c.closed
			c.forceFlag = false
			c.mu.Unlock()
			if hasMore {
				arm()
			} else {
				disarm()
			}
		case <-c.wakeCh:
			c.mu.Lock()
			force := c.forceFlag
			c.forceFlag = false
			c.mu.Unlock()
			if force {
				c.flush()
			}
			c.mu.Lock()
			hasParts := len(c.parts) > 0 && !c.closed
			c.mu.Unlock()
			if hasParts {
				// Arm when no timer running or force flush just happened. Stale
				// wake tokens (buffer already non-empty with timer running and
				// force=false) are harmless no-ops — existing timer still fires.
				if force || timerC == nil {
					arm()
				}
			} else {
				disarm()
			}
		}
	}
}

// close rejects further adds, stops the worker and waits for its final flush to
// complete publishing before returning. Safe via sync.Once; never drops tail
// text (unlike ZCode's connection-teardown dispose(), which is for socket close
// not end-of-stream — our close is ALWAYS stream-end style flush-then-join).
func (c *deltaBatcher) close() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.stopCh)
		<-c.doneCh
	})
}
