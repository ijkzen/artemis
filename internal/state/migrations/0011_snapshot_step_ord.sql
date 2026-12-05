-- +goose Up
-- A step number restarts at 1 for every execution, so it cannot order the
-- snapshots of one session across turns. step_ord is the session-wide
-- monotonic ordinal of the step a snapshot belongs to: the start and end
-- snapshots of one step share it, and retention counts distinct step_ord
-- values rather than step numbers.
ALTER TABLE snapshots ADD COLUMN step_ord INTEGER NOT NULL DEFAULT 0;
CREATE INDEX snapshots_by_step_ord ON snapshots(session_id, step_ord);
