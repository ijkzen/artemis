-- +goose Up
-- Scheduled tasks and their run ledger. Automations are server-owned
-- administrative rows, not event-sourced: the scheduler and the API share the
-- same durable definition and run history.
CREATE TABLE automations (
  id                TEXT PRIMARY KEY,              -- aut_
  workspace_id      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  title             TEXT NOT NULL,
  prompt            TEXT NOT NULL,
  cron_expr         TEXT NOT NULL,
  schedule_rule_json TEXT,                          -- NULL when the cron expression is authoritative
  model             TEXT NOT NULL DEFAULT '',
  recurring         INTEGER NOT NULL DEFAULT 1 CHECK (recurring IN (0, 1)),
  max_runs          INTEGER,
  end_at            INTEGER,
  enabled           INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
  lifecycle_status  TEXT NOT NULL DEFAULT 'active'
                    CHECK (lifecycle_status IN ('active', 'paused', 'completed', 'failed')),
  run_count         INTEGER NOT NULL DEFAULT 0,
  next_run_at       INTEGER,
  last_run_at       INTEGER,
  dispatch_status   TEXT NOT NULL DEFAULT 'idle'
                    CHECK (dispatch_status IN ('idle', 'claimed', 'dispatched', 'failed_to_dispatch')),
  dispatch_attempts INTEGER NOT NULL DEFAULT 0,
  retry_at          INTEGER,
  last_error        TEXT NOT NULL DEFAULT '',
  created_ms        INTEGER NOT NULL,
  updated_ms        INTEGER NOT NULL
) STRICT;
CREATE INDEX automations_by_due ON automations(enabled, lifecycle_status, next_run_at);

CREATE TABLE automation_runs (
  run_id            TEXT PRIMARY KEY,              -- aut_:scheduledAt or aut_:manual:run_
  automation_id     TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
  workspace_id      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  trigger           TEXT NOT NULL CHECK (trigger IN ('schedule', 'manual')),
  scheduled_at      INTEGER,
  dispatch_status   TEXT NOT NULL DEFAULT 'claimed'
                    CHECK (dispatch_status IN ('claimed', 'dispatched', 'failed_to_dispatch', 'skipped')),
  outcome           TEXT NOT NULL DEFAULT ''
                    CHECK (outcome IN ('', 'running', 'succeeded', 'failed', 'stopped')),
  session_id        TEXT,
  error             TEXT NOT NULL DEFAULT '',
  attempts          INTEGER NOT NULL DEFAULT 0,
  created_ms        INTEGER NOT NULL,
  updated_ms        INTEGER NOT NULL
) STRICT;
CREATE INDEX automation_runs_by_automation ON automation_runs(automation_id, created_ms DESC, run_id DESC);
CREATE INDEX automation_runs_open ON automation_runs(outcome) WHERE outcome = 'running';

-- +goose Down
DROP TABLE automation_runs;
DROP TABLE automations;
