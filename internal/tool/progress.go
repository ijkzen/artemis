package tool

import (
	"context"
	"sync"
)

// progressGate binds one session-level Progress callback to a single running
// call. Holding mu across base keeps per-call progress ordered and guarantees
// no report is in flight after finish returns, so Execute never returns while
// a progress publication is still racing its terminal event.
type progressGate struct {
	mu        sync.Mutex
	ctx       context.Context
	base      func(update ProgressUpdate)
	callID    string
	tool      string
	messageID string
	done      bool
}

func newProgressGate(ctx context.Context, base func(update ProgressUpdate), callID, tool, messageID string) *progressGate {
	return &progressGate{ctx: ctx, base: base, callID: callID, tool: tool, messageID: messageID}
}

func (g *progressGate) report(update ProgressUpdate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done || g.base == nil || g.ctx.Err() != nil {
		return
	}
	if update.Phase == "" {
		if update.Delta != "" {
			update.Phase = "output"
		} else {
			update.Phase = "status"
		}
	}
	update.ToolCallID = g.callID
	update.Tool = g.tool
	update.MessageID = g.messageID
	g.base(update)
}

func (g *progressGate) setTool(tool string) {
	g.mu.Lock()
	g.tool = tool
	g.mu.Unlock()
}

func (g *progressGate) finish() {
	g.mu.Lock()
	g.done = true
	g.mu.Unlock()
}
