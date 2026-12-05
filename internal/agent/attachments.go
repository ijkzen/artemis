package agent

import (
	"context"
	"io"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// attachmentPart loads one stored attachment into the provider message shape.
// Image normalization and the text caps are applied at request build; the
// stored blob stays the original bytes.
func (r *Runtime) attachmentPart(ctx context.Context, attachment state.Attachment) provider.ContentPart {
	part := provider.ContentPart{
		Filename: attachment.Filename,
		MIME:     attachment.MIME,
		Size:     attachment.Size,
	}
	switch attachment.Kind {
	case media.KindText, media.KindDirectory:
		// The lowerer caps text at 128 KiB per attachment; reading a byte
		// beyond the cap is enough to know the rest is truncated.
		content, err := r.readAttachmentLimit(ctx, attachment.ID, media.MaxInlineTextBytes+1)
		if err != nil {
			r.log.Warn("agent: read text attachment", "attachment", attachment.ID, "error", err)
			return unavailablePart(part)
		}
		part.Kind = provider.ContentKind(attachment.Kind)
		part.Text = string(content)
	case media.KindImage:
		content, err := r.readAttachment(ctx, attachment.ID)
		if err != nil {
			r.log.Warn("agent: read image attachment", "attachment", attachment.ID, "error", err)
			return unavailablePart(part)
		}
		normalized, mime, err := media.NormalizeImage(content, attachment.MIME)
		if err != nil {
			r.log.Warn("agent: normalize image attachment", "attachment", attachment.ID, "error", err)
			return unavailablePart(part)
		}
		part.Kind = provider.ContentImage
		part.MIME = mime
		part.Data = normalized
	case media.KindPDF:
		content, err := r.readAttachment(ctx, attachment.ID)
		if err != nil {
			r.log.Warn("agent: read PDF attachment", "attachment", attachment.ID, "error", err)
			return unavailablePart(part)
		}
		part.Kind = provider.ContentPDF
		part.Data = content
	default:
		part.Kind = provider.ContentBinary
	}
	return part
}

// unavailablePart degrades an unreadable attachment to the labeled
// placeholder, so a missing blob never silently drops a file.
func unavailablePart(part provider.ContentPart) provider.ContentPart {
	part.Kind = provider.ContentBinary
	part.Data = nil
	part.Text = ""
	return part
}

// readAttachment reads a stored blob, bounded by the single-attachment limit.
func (r *Runtime) readAttachment(ctx context.Context, id string) ([]byte, error) {
	return r.readAttachmentLimit(ctx, id, media.MaxUploadBytes)
}

// readAttachmentLimit reads at most limit bytes of a stored blob. Content
// beyond the limit is not loaded: callers that need to know it was longer
// read one byte past their cap.
func (r *Runtime) readAttachmentLimit(ctx context.Context, id string, limit int64) ([]byte, error) {
	file, _, err := r.store.OpenAttachment(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return nil, err
	}
	return content, nil
}

// toolContentParts converts a tool result's file parts into provider parts.
// The attachment metadata comes from storage; the content part only names it.
func (r *Runtime) toolContentParts(ctx context.Context, content []protocol.ToolContentPart) []provider.ContentPart {
	var parts []provider.ContentPart
	for _, part := range content {
		if part.Type != "file" || part.AttachmentID == "" {
			continue
		}
		attachment, err := r.store.GetAttachment(ctx, part.AttachmentID)
		if err != nil {
			r.log.Warn("agent: resolve tool attachment", "attachment", part.AttachmentID, "error", err)
			parts = append(parts, unavailablePart(provider.ContentPart{
				Filename: part.Name,
				MIME:     part.MIME,
			}))
			continue
		}
		parts = append(parts, r.attachmentPart(ctx, *attachment))
	}
	return parts
}
