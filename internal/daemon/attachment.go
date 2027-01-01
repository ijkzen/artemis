package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// attachmentStore adapts the state store to the tool runtime's attachment
// seam, so the read tool can store media without importing storage.
type attachmentStore struct {
	store *state.Store
}

// StoreAttachment implements tool.AttachmentStore.
func (a attachmentStore) StoreAttachment(ctx context.Context, in tool.AttachmentInput) (*tool.Attachment, error) {
	attachment, err := a.store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: in.SessionID,
		Filename:  in.Filename,
		Reader:    in.Reader,
		RefType:   in.RefType,
		RefID:     in.RefID,
	})
	if err != nil {
		return nil, err
	}
	return &tool.Attachment{
		ID:       attachment.ID,
		Filename: attachment.Filename,
		MIME:     attachment.MIME,
		Kind:     string(attachment.Kind),
		Size:     attachment.Size,
		SHA256:   attachment.SHA256,
	}, nil
}

// CreateAttachment implements POST /api/v1/attachments.
func (h *Handler) CreateAttachment(ctx context.Context, req *protocol.CreateAttachmentReq) (*protocol.Attachment, error) {
	if len(req.File) != 1 || req.File[0].File == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "the multipart body must carry exactly one file part")
	}
	file := req.File[0]
	if _, err := h.store.GetSession(ctx, string(req.SessionID)); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	attachment, err := h.store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: string(req.SessionID),
		Filename:  file.Name,
		Reader:    file.File,
		MaxBytes:  media.MaxUploadBytes,
	})
	if err != nil {
		if errors.Is(err, state.ErrAttachmentTooLarge) {
			return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
				"payload_too_large", "the attachment exceeds the 20 MiB limit")
		}
		if errors.Is(err, state.ErrNotFound) {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		return nil, err
	}
	return toAttachment(attachment), nil
}

// CreateAttachmentListing implements POST /api/v1/attachments/listing.
func (h *Handler) CreateAttachmentListing(ctx context.Context, req *protocol.CreateAttachmentListingRequest) (*protocol.Attachment, error) {
	// The listing header quotes the path, so a path longer than a tool path
	// limit could not fit the listing's own size cap.
	if req.Path == "" || len(req.Path) > 4096 {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_path", "path is not a directory inside the workspace")
	}
	session, err := h.store.GetSession(ctx, string(req.SessionID))
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	workspace, err := h.store.GetWorkspace(ctx, session.WorkspaceID)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	additionalRoots, addErr := h.store.SessionAdditionalDirectories(ctx, workspace, session)
	if addErr != nil {
		return nil, addErr
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:      session.Directory,
		WorkspaceRoot:   workspace.Root,
		AdditionalRoots: additionalRoots,
	})
	if err != nil {
		return nil, err
	}
	target, err := jail.Resolve(req.Path)
	if err != nil || !target.Exists || !target.IsDir {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_path", "path is not a directory inside the workspace")
	}
	entries, err := target.ReadDir()
	if err != nil {
		if errors.Is(err, pathjail.ErrNotDirectory) {
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_path", "path is not a directory inside the workspace")
		}
		return nil, err
	}

	content := renderListing(entries)
	base := filepath.Base(target.Canonical)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "root"
	}
	attachment, err := h.store.CreateDirectoryAttachment(ctx, session.ID,
		base+".listing.md", content)
	if err != nil {
		return nil, err
	}
	return toAttachment(attachment), nil
}

// renderListing builds the bounded body of a directory listing. Each line is
// `name (type, size)`; the truncation marker is reserved inside the size cap,
// so the result always fits the attachment limit.
func renderListing(entries []pathjail.DirEntry) []byte {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	const marker = "\n[listing truncated]\n"
	budget := media.MaxListingBytes - len(marker)
	var listing strings.Builder
	for i, entry := range entries {
		if i >= media.MaxListingEntries {
			listing.WriteString(marker)
			break
		}
		kind := "file"
		switch {
		case entry.IsLink:
			kind = "symlink"
		case entry.IsDir:
			kind = "directory"
		}
		line := fmt.Sprintf("%s (%s, %d)\n", sanitizeListingName(entry.Name), kind, entry.Size)
		if listing.Len()+len(line) > budget {
			listing.WriteString(marker)
			break
		}
		listing.WriteString(line)
	}
	return []byte(listing.String())
}

// sanitizeListingName keeps one filename on one listing line.
func sanitizeListingName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, name)
}

// GetAttachment implements GET /api/v1/attachments/{id}.
func (h *Handler) GetAttachment(ctx context.Context, params protocol.GetAttachmentParams) (protocol.GetAttachmentRes, error) {
	file, attachment, err := h.store.OpenAttachment(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "attachment_not_found", "attachment not found")
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{
		"filename": attachment.Filename,
	})
	return attachmentResponse(attachment.MIME, file, disposition), nil
}

// attachmentResponse selects the generated binary response matching the
// stored MIME type. The stored type is served; there is no sniffing and no
// inline rendering.
func attachmentResponse(mimeType string, data io.Reader, disposition string) protocol.GetAttachmentRes {
	contentDisposition := protocol.NewOptString(disposition)
	options := protocol.NewOptString("nosniff")
	switch mimeType {
	case media.MIMEPNG:
		return &protocol.GetAttachmentOKImagePNGHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKImagePNG{Data: data},
		}
	case media.MIMEJPEG:
		return &protocol.GetAttachmentOKImageJpegHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKImageJpeg{Data: data},
		}
	case media.MIMEGIF:
		return &protocol.GetAttachmentOKImageGIFHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKImageGIF{Data: data},
		}
	case media.MIMEWebP:
		return &protocol.GetAttachmentOKImageWEBPHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKImageWEBP{Data: data},
		}
	case media.MIMEPDF:
		return &protocol.GetAttachmentOKApplicationPdfHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKApplicationPdf{Data: data},
		}
	case media.MIMETextPlain:
		return &protocol.GetAttachmentOKTextPlainHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKTextPlain{Data: data},
		}
	case media.MIMEMarkdown:
		return &protocol.GetAttachmentOKTextMarkdownHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKTextMarkdown{Data: data},
		}
	default:
		return &protocol.GetAttachmentOKApplicationOctetStreamHeaders{
			ContentDisposition: contentDisposition, XContentTypeOptions: options,
			Response: protocol.GetAttachmentOKApplicationOctetStream{Data: data},
		}
	}
}

// DeleteAttachment implements DELETE /api/v1/attachments/{id}.
func (h *Handler) DeleteAttachment(ctx context.Context, params protocol.DeleteAttachmentParams) error {
	err := h.store.DeleteAttachment(ctx, string(params.ID))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, state.ErrAttachmentReferenced):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"attachment_referenced", "the attachment is still referenced")
	case errors.Is(err, state.ErrNotFound):
		return notFound(err, "attachment_not_found", "attachment not found")
	default:
		return err
	}
}

// toAttachment converts stored metadata to its wire shape.
func toAttachment(attachment *state.Attachment) *protocol.Attachment {
	out := &protocol.Attachment{
		ID:       protocol.ID(attachment.ID),
		Filename: attachment.Filename,
		Mime:     attachment.MIME,
		Size:     attachment.Size,
		SHA256:   attachment.SHA256,
		Kind:     protocol.AttachmentKind(attachment.Kind),
	}
	if attachment.Width > 0 {
		out.Width = protocol.NewOptInt32(int32(attachment.Width))
	}
	if attachment.Height > 0 {
		out.Height = protocol.NewOptInt32(int32(attachment.Height))
	}
	return out
}

// toMessageAttachments converts stored metadata to the message wire shape.
func toMessageAttachments(attachments []state.Attachment) []protocol.Attachment {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]protocol.Attachment, len(attachments))
	for i := range attachments {
		out[i] = *toAttachment(&attachments[i])
	}
	return out
}
