package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Revert errors, matched with errors.Is. The HTTP layer maps them to stable
// conflict codes.
var (
	// ErrSnapshotsDisabled reports a session whose directory is not a Git work
	// tree, or a runtime built without a snapshot manager.
	ErrSnapshotsDisabled = errors.New("agent: snapshots are disabled for this session")
	// ErrSnapshotNotFound reports a snapshot ID that does not name a step
	// boundary of this session.
	ErrSnapshotNotFound = errors.New("agent: snapshot not found")
	// ErrRevertCrossesCompaction reports a boundary at or before the newest
	// compaction. Reverting there would truncate messages the summary replaces.
	ErrRevertCrossesCompaction = errors.New("agent: the revert boundary crosses a compaction")
	// ErrActiveChildren reports a child session created after the boundary
	// that is still working; its work cannot be part of the plan.
	ErrActiveChildren = errors.New("agent: a subagent created after the boundary is still working")
	// ErrRevertStaged reports a second, different revert while one is staged.
	ErrRevertStaged = errors.New("agent: a different revert is already staged")
	// ErrRevertNotStaged reports a commit with nothing, or a different revert,
	// staged.
	ErrRevertNotStaged = errors.New("agent: no matching revert is staged")
)

// StageRevert computes the file plan from the current worktree to a step
// snapshot, records it, and restores the files. Projections are untouched
// until CommitRevert. Staging the same snapshot twice returns the stored plan.
func (r *Runtime) StageRevert(ctx context.Context, sessionID, snapshotID string) (*state.StagedRevert, error) {
	if !r.beginRevert(sessionID) {
		return nil, ErrSessionBusy
	}
	defer r.endRevert(sessionID)

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if r.opts.Snapshots == nil {
		return nil, ErrSnapshotsDisabled
	}
	// A non-Git session has no snapshots to return to; say so before the
	// target lookup, so the client sees the disabled state rather than a
	// missing-ID error.
	if err := r.opts.Snapshots.Available(ctx, session.Directory); err != nil {
		return nil, ErrSnapshotsDisabled
	}
	target, err := r.revertTarget(ctx, sessionID, snapshotID)
	if err != nil {
		return nil, err
	}
	if err := r.checkRevertBoundary(ctx, sessionID, target); err != nil {
		return nil, err
	}

	existing, err := r.store.StagedRevert(ctx, sessionID)
	switch {
	case err == nil && existing.SnapshotID == target.ID:
		return existing, nil
	case err == nil:
		return nil, ErrRevertStaged
	case !errors.Is(err, state.ErrNotFound):
		return nil, err
	}

	original, err := r.opts.Snapshots.Capture(ctx, session.WorkspaceID, session.Directory)
	if err != nil {
		return nil, revertSnapshotError(err)
	}
	files, err := r.opts.Snapshots.ChangedFiles(ctx, session.WorkspaceID, session.Directory,
		original.TreeID, target.TreeID)
	if err != nil {
		return nil, revertSnapshotError(err)
	}
	diff, err := r.opts.Snapshots.Diff(ctx, session.WorkspaceID, session.Directory,
		original.TreeID, target.TreeID)
	if err != nil {
		return nil, revertSnapshotError(err)
	}
	plan := make([]state.SnapshotFile, len(files))
	for i, file := range files {
		plan[i] = state.SnapshotFile{Path: file.Path, Status: file.Status}
	}
	staged := state.StagedRevert{
		SnapshotID:         target.ID,
		Step:               target.Step,
		BoundaryEventSeq:   target.EventSeq,
		TargetTreeID:       target.TreeID,
		OriginalSnapshotID: original.ID,
		OriginalTreeID:     original.TreeID,
		MessageOrd:         target.MessageOrd,
		Files:              plan,
		Diff:               diff,
		CreatedMs:          time.Now().UnixMilli(),
	}
	if err := r.store.StageRevert(ctx, sessionID, state.Snapshot{
		ID:        original.ID,
		SessionID: sessionID,
		Step:      target.Step,
		Kind:      state.SnapshotKindRevertOriginal,
		TreeID:    original.TreeID,
		Files:     plan,
	}, staged); err != nil {
		return nil, err
	}
	if err := r.opts.Snapshots.Restore(ctx, session.WorkspaceID, session.Directory,
		original.TreeID, target.TreeID); err != nil {
		// Put the files back before discarding the stage, so a failed stage
		// leaves the worktree as it found it. If the rollback itself fails,
		// the stage stays and ClearRevert can retry it.
		rollback, cancel := persistContext(ctx)
		defer cancel()
		if rollbackErr := r.opts.Snapshots.Restore(rollback, session.WorkspaceID, session.Directory,
			target.TreeID, original.TreeID); rollbackErr != nil {
			r.log.Error("agent: roll back a failed revert stage", "session", sessionID, "error", rollbackErr)
			return nil, err
		}
		if _, clearErr := r.store.ClearRevert(rollback, sessionID, staged.SnapshotID); clearErr != nil {
			r.log.Warn("agent: drop a rolled-back revert", "session", sessionID, "error", clearErr)
		}
		return nil, err
	}
	return &staged, nil
}

// CommitRevert restores the target snapshot (the stage already applied it, but
// files may have changed since), appends session.revert.committed, and drops
// the staged state. The projection truncates messages, inbox items, and todos
// at the boundary; the event log keeps the history.
func (r *Runtime) CommitRevert(ctx context.Context, sessionID, snapshotID string) error {
	if !r.beginRevert(sessionID) {
		return ErrSessionBusy
	}
	defer r.endRevert(sessionID)

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if r.opts.Snapshots == nil {
		return ErrSnapshotsDisabled
	}
	staged, err := r.store.StagedRevert(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		return ErrRevertNotStaged
	}
	if err != nil {
		return err
	}
	if staged.SnapshotID != snapshotID {
		return ErrRevertNotStaged
	}
	target, err := r.revertTarget(ctx, sessionID, staged.SnapshotID)
	if err != nil {
		// The pinned boundary snapshot is gone. The staged plan can no longer
		// be applied; say so rather than committing a half-plan.
		return ErrRevertNotStaged
	}
	if err := r.checkRevertBoundary(ctx, sessionID, target); err != nil {
		return err
	}

	current, err := r.opts.Snapshots.Capture(ctx, session.WorkspaceID, session.Directory)
	if err != nil {
		return revertSnapshotError(err)
	}
	if err := r.opts.Snapshots.Restore(ctx, session.WorkspaceID, session.Directory,
		current.TreeID, staged.TargetTreeID); err != nil {
		return revertSnapshotError(err)
	}

	last, err := r.revertMessageBoundary(ctx, sessionID, staged.MessageOrd)
	if err != nil {
		return err
	}
	_, err = r.store.CommitRevert(ctx, sessionID, *staged, protocol.SessionRevertCommittedData{
		SnapshotID:       staged.SnapshotID,
		Step:             staged.Step,
		BoundaryEventSeq: staged.BoundaryEventSeq,
		LastMessageID:    last.ID,
		LastMessageMs:    last.CreatedMs,
	})
	return err
}

// ClearRevert restores the files captured before the stage and discards the
// plan. Clearing with no staged revert is a no-op.
func (r *Runtime) ClearRevert(ctx context.Context, sessionID string) error {
	if !r.beginRevert(sessionID) {
		return ErrSessionBusy
	}
	defer r.endRevert(sessionID)

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	staged, err := r.store.StagedRevert(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.opts.Snapshots == nil {
		return ErrSnapshotsDisabled
	}
	current, err := r.opts.Snapshots.Capture(ctx, session.WorkspaceID, session.Directory)
	if err != nil {
		return revertSnapshotError(err)
	}
	if err := r.opts.Snapshots.Restore(ctx, session.WorkspaceID, session.Directory,
		current.TreeID, staged.OriginalTreeID); err != nil {
		return revertSnapshotError(err)
	}
	_, err = r.store.ClearRevert(ctx, sessionID, staged.SnapshotID)
	return err
}

// revertTarget returns the step snapshot a revert may return to. A revert
// original snapshot is administrative and never a target.
func (r *Runtime) revertTarget(ctx context.Context, sessionID, snapshotID string) (*state.Snapshot, error) {
	target, err := r.store.GetSnapshot(ctx, snapshotID)
	if errors.Is(err, state.ErrNotFound) {
		return nil, ErrSnapshotNotFound
	}
	if err != nil {
		return nil, err
	}
	if target.SessionID != sessionID || target.Kind == state.SnapshotKindRevertOriginal ||
		target.EventSeq == 0 {
		return nil, ErrSnapshotNotFound
	}
	return target, nil
}

// checkRevertBoundary enforces the two cross-cutting conditions: a boundary at
// or before the newest compaction, and a child created after the boundary that
// is still working.
func (r *Runtime) checkRevertBoundary(ctx context.Context, sessionID string, target *state.Snapshot) error {
	seq, ok, err := r.store.LatestCompactionSeq(ctx, sessionID)
	if err != nil {
		return err
	}
	if ok && target.EventSeq <= seq {
		return ErrRevertCrossesCompaction
	}
	active, err := r.store.ActiveDescendantsCreatedAfter(ctx, sessionID, target.CreatedMs)
	if err != nil {
		return err
	}
	if len(active) > 0 {
		return ErrActiveChildren
	}
	return nil
}

// revertMessageBoundary returns the message kept as the last one of the
// boundary. A zero ordinal keeps nothing. The snapshot's ordinal was recorded
// when the step event was projected; messages before it are still exactly the
// ones the boundary saw.
func (r *Runtime) revertMessageBoundary(ctx context.Context, sessionID string, ordinal int64) (state.Message, error) {
	if ordinal <= 0 {
		return state.Message{}, nil
	}
	messages, err := r.store.ListMessages(ctx, sessionID)
	if err != nil {
		return state.Message{}, err
	}
	if ordinal > int64(len(messages)) {
		return state.Message{}, fmt.Errorf("agent: revert boundary names message %d of %d", ordinal, len(messages))
	}
	return messages[ordinal-1], nil
}

// revertSnapshotError maps a disabled snapshot directory to the sentinel the
// API reports; every other failure passes through.
func revertSnapshotError(err error) error {
	if errors.Is(err, snapshot.ErrDisabled) {
		return ErrSnapshotsDisabled
	}
	return err
}
