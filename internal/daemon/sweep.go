package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/state"
)

// staleTempAge is how old a write temp file must be before startup removes
// it. A file younger than this may belong to a write that is still running.
const staleTempAge = time.Hour

// sweepStaleWriteTemps removes crash-left write temp files from every
// registered workspace root. It is best effort and must not delay serving: a
// failure is logged and the sweep moves on.
func sweepStaleWriteTemps(ctx context.Context, store *state.Store, logger *slog.Logger) {
	cursor := ""
	for {
		workspaces, next, err := store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("daemon: list workspaces for temp sweep", "error", err)
			}
			return
		}
		for _, workspace := range workspaces {
			if ctx.Err() != nil {
				return
			}
			removed, err := pathjail.SweepTempFiles(workspace.Root, staleTempAge)
			if err != nil {
				logger.Warn("daemon: sweep stale write temp files", "root", workspace.Root, "error", err)
			}
			if removed > 0 {
				logger.Info("daemon: removed stale write temp files", "root", workspace.Root, "count", removed)
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
}
