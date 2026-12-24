package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/ijkzen/artemis/internal/retention"
)

// retentionSweepTimeout bounds one retention pass, so a slow object database
// cannot hold startup or shutdown.
const retentionSweepTimeout = 2 * time.Minute

// sweepRetention repeats the startup retention pass on a bounded timer. It
// does not run another pass immediately: Start already performed one before
// the listener opened.
func sweepRetention(ctx context.Context, sweeper *retention.Sweeper, logger *slog.Logger) {
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, retentionSweepTimeout)
			report, err := sweeper.Sweep(sweepCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn("daemon: retention sweep", "error", err)
			} else {
				logger.Info("daemon: retention sweep", "report", report)
			}
		}
	}
}
