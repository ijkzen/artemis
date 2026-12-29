package agent

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/protocol"
)

// captureStep records the session directory as a step-boundary snapshot. A
// missing manager, a non-Git directory, or a Git failure never fails the step:
// snapshots are auxiliary, so the step event simply carries no snapshot.
func (r *Runtime) captureStep(ctx context.Context, sessionID string) *snapshot.Artifact {
	if r.opts.Snapshots == nil {
		return nil
	}
	_, finish := beginSimpleSpanTrace(r.opts.Telemetry, ctx, spanSnapshot)
	outcome := "failed"
	defer func() { finish(outcome) }()

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("agent: read session for a snapshot", "session", sessionID, "error", err)
		}
		return nil
	}
	artifact, err := r.opts.Snapshots.Capture(ctx, session.WorkspaceID, session.Directory)
	if err != nil {
		if errors.Is(err, snapshot.ErrDisabled) {
			outcome = "skipped"
			if _, loaded := r.snapshotDisabled.LoadOrStore(sessionID, session.WorkspaceID); !loaded {
				r.log.Warn("agent: snapshots disabled: the session directory is not a Git work tree",
					"session", sessionID, "directory", session.Directory)
			}
			return nil
		}
		if ctx.Err() == nil {
			r.log.Warn("agent: capture step snapshot", "session", sessionID, "error", err)
		}
		return nil
	}
	outcome = "succeeded"
	// A directory that became a work tree (git init) starts capturing again.
	r.snapshotDisabled.Delete(sessionID)
	return &artifact
}

// changedFiles lists the files a step changed between its start and end
// snapshots. Without both snapshots there are no changes to report.
func (r *Runtime) changedFiles(ctx context.Context, sessionID string, start, end *snapshot.Artifact) []protocol.SnapshotFileData {
	if start == nil || end == nil {
		return nil
	}
	_, finish := beginSimpleSpanTrace(r.opts.Telemetry, ctx, spanSnapshot)
	outcome := "failed"
	defer func() { finish(outcome) }()

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("agent: read session for a snapshot diff", "session", sessionID, "error", err)
		}
		return nil
	}
	changes, err := r.opts.Snapshots.ChangedFiles(ctx, session.WorkspaceID, session.Directory, start.TreeID, end.TreeID)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("agent: diff step snapshots", "session", sessionID, "error", err)
		}
		return nil
	}
	outcome = "succeeded"
	files := make([]protocol.SnapshotFileData, len(changes))
	for i, change := range changes {
		files[i] = protocol.SnapshotFileData{Path: change.Path, Status: change.Status}
	}
	return files
}
