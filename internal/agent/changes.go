package agent

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
)

// Change scopes: the diff's baseline is the latest turn's start or the
// session's first snapshot.
const (
	ChangeScopeTurn    = "turn"
	ChangeScopeSession = "session"
)

// ErrSnapshotsDisabled reports a session whose directory is not a Git work
// tree, or a runtime built without a snapshot manager.
var ErrSnapshotsDisabled = errors.New("agent: snapshots are disabled for this session")

// SessionChanges computes the session directory's file changes against a
// baseline snapshot: the latest turn's start for ChangeScopeTurn, the
// session's first snapshot for ChangeScopeSession. The current tree is
// captured fresh, so the result reflects the worktree as the client asks.
//
// The read never touches the session's execution state: snapshots are
// auxiliary plumbing, and capturing runs against the shadow object
// database, not the user's repository.
func (r *Runtime) SessionChanges(ctx context.Context, sessionID, scope string) ([]snapshot.FileChangeDetail, string, error) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, "", err
		}
		return nil, "", err
	}
	if r.opts.Snapshots == nil {
		return nil, "", ErrSnapshotsDisabled
	}
	if err := r.opts.Snapshots.Available(ctx, session.Directory); err != nil {
		return nil, "", ErrSnapshotsDisabled
	}
	snapshots, err := r.store.ListSnapshots(ctx, sessionID)
	if err != nil {
		return nil, "", err
	}
	baseline := pickBaseline(snapshots, scope)
	if baseline == nil {
		// A Git directory that has run no step yet has nothing to diff
		// against, and honestly reports no changes.
		return []snapshot.FileChangeDetail{}, "", nil
	}
	current, err := r.opts.Snapshots.Capture(ctx, session.WorkspaceID, session.Directory)
	if err != nil {
		return nil, "", err
	}
	details, err := r.opts.Snapshots.Changes(ctx, session.WorkspaceID, session.Directory,
		baseline.TreeID, current.TreeID)
	if err != nil {
		return nil, "", err
	}
	return details, baseline.ID, nil
}

// pickBaseline chooses the diff's baseline snapshot: the newest turn start
// for a turn-scoped diff, the session's oldest snapshot otherwise. Nil when
// the session holds no snapshot at all.
func pickBaseline(snapshots []state.Snapshot, scope string) *state.Snapshot {
	if len(snapshots) == 0 {
		return nil
	}
	if scope == ChangeScopeTurn {
		for i := len(snapshots) - 1; i >= 0; i-- {
			if snapshots[i].Step == 1 && snapshots[i].Kind == state.SnapshotKindStepStart {
				return &snapshots[i]
			}
		}
	}
	return &snapshots[0]
}
