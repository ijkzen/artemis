-- +goose Up
-- Attachments are metadata rows over content-addressed blobs. The bytes live
-- in the blob store; only the digest, classification, and display name are
-- durable. Rows are administrative, like workspaces: an event references an
-- attachment by ID and the row is never rebuilt from the log.
CREATE TABLE attachments (
  id           TEXT PRIMARY KEY,            -- att_
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  filename     TEXT NOT NULL,
  mime         TEXT NOT NULL,
  size         INTEGER NOT NULL,
  sha256       TEXT NOT NULL,               -- lowercase hex digest of the blob
  kind         TEXT NOT NULL
               CHECK (kind IN ('text','image','pdf','directory','binary')),
  width        INTEGER NOT NULL DEFAULT 0,  -- images only
  height       INTEGER NOT NULL DEFAULT 0,  -- images only
  created_ms   INTEGER NOT NULL
) STRICT;
CREATE INDEX attachments_by_session ON attachments(session_id, created_ms, id);
CREATE INDEX attachments_by_hash ON attachments(sha256);

-- References are the GC roots: an attachment is live while any row names it.
-- ref_type 'message' names the user message a prompt part belongs to;
-- 'tool_call' names the tool-call event whose result carries the attachment.
-- ord keeps the part order inside one reference owner stable.
CREATE TABLE attachment_refs (
  attachment_id TEXT NOT NULL REFERENCES attachments(id) ON DELETE CASCADE,
  ref_type      TEXT NOT NULL CHECK (ref_type IN ('message','tool_call')),
  ref_id        TEXT NOT NULL,
  ord           INTEGER NOT NULL DEFAULT 0,
  created_ms    INTEGER NOT NULL,
  PRIMARY KEY (attachment_id, ref_type, ref_id)
) STRICT;
CREATE INDEX attachment_refs_by_owner ON attachment_refs(ref_type, ref_id, ord);
