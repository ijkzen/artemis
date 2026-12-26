package clientcore

import (
	"context"
	"fmt"
)

// RefreshLists fetches the server's workspace and session summary lists on
// its live connection and waits until this server's owner goroutine has
// applied them to the projections. Once it returns nil, readers see the
// refreshed rows (or every list mutation queued ahead of them), which lets a
// pull-to-refresh caller retract its indicator without racing the rows.
func (s *ServerCore) RefreshLists(ctx context.Context) error {
	if err := s.Connection().RefreshLists(ctx); err != nil {
		return fmt.Errorf("clientcore: refresh server lists: %w", err)
	}
	applied := make(chan struct{})
	if !s.enqueue(func() { close(applied) }) {
		return ErrUnknownServer
	}
	select {
	case <-applied:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("clientcore: refresh server lists: %w", ctx.Err())
	case <-s.done:
		return ErrUnknownServer
	}
}
