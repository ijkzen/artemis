package daemon

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// ExportSession implements GET /api/v1/sessions/{id}/export. The plan is
// prepared synchronously, so 404, 409, and 413 are real HTTP statuses; the zip
// itself then streams through a pipe from the plan's consistent read
// transaction.
func (h *Handler) ExportSession(ctx context.Context, params protocol.ExportSessionParams) (*protocol.ExportSessionOKHeaders, error) {
	sessionID := string(params.ID)
	plan, err := h.store.PrepareExport(ctx, sessionID, params.IncludeChildren.Or(true))
	switch {
	case err == nil:
	case errors.Is(err, state.ErrSessionBusy):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"busy", "session has an active execution; interrupt it first")
	case errors.Is(err, state.ErrExportTooLarge):
		return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
			"export_too_large", "the session archive exceeds the 250 MiB limit")
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "session_not_found", "session not found")
	default:
		return nil, err
	}

	reader, writer := io.Pipe()
	go func() {
		defer func() { _ = plan.Close() }()
		if err := plan.WriteTo(ctx, writer); err != nil {
			_ = writer.CloseWithError(err)
			return
		}
		_ = writer.Close()
	}()
	// A client that leaves mid-stream cancels the request; unblocking the pipe
	// writer lets the export transaction close instead of leaking. A direct
	// in-process call may carry a context with no Done channel.
	if done := ctx.Done(); done != nil {
		go func() {
			<-done
			_ = reader.CloseWithError(ctx.Err())
		}()
	}

	disposition := mime.FormatMediaType("attachment", map[string]string{
		"filename": sessionID + ".artemis-session.zip",
	})
	return &protocol.ExportSessionOKHeaders{
		ContentDisposition: protocol.NewOptString(disposition),
		Response:           protocol.ExportSessionOK{Data: reader},
	}, nil
}

// ImportSessions implements POST /api/v1/sessions/import. The store validates
// the archive before committing any session.
func (h *Handler) ImportSessions(ctx context.Context, req *protocol.ImportSessionsReq) (*protocol.ImportResult, error) {
	if len(req.File) != 1 || req.File[0].File == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "the multipart body must carry exactly one file part")
	}
	file := req.File[0]
	result, err := h.store.ImportSessions(ctx, string(req.WorkspaceID), file.File)
	switch {
	case err == nil:
	case errors.Is(err, state.ErrImportInvalid):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_import", "the archive is malformed or inconsistent")
	case errors.Is(err, state.ErrImportTooLarge):
		return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
			"import_too_large", "the archive exceeds the 250 MiB limit")
	case errors.Is(err, state.ErrIDConflict):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"id_conflict", "a session in the archive already exists with different content")
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	default:
		return nil, err
	}
	ids := make([]protocol.ID, len(result.SessionIDs))
	for i, id := range result.SessionIDs {
		ids[i] = protocol.ID(id)
	}
	return &protocol.ImportResult{
		RootSessionID: protocol.ID(result.RootSessionID),
		SessionIDs:    ids,
		Created:       int64(result.Created),
		Skipped:       int64(result.Skipped),
	}, nil
}
