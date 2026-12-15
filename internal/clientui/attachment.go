package clientui

import (
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
)

// The attachment viewers' shared rules: which attachments a chip opens, and
// how a text preview bounds itself. The classification is the reference's
// one shared whitelist (packages/shared/src/media-preview.ts), so a chip's
// affordance and the viewers never drift apart.

// AttachmentViewKind names the viewer an attachment chip opens.
type AttachmentViewKind string

const (
	// AttachmentViewNone marks an attachment no viewer covers; its chip
	// stays still, as the reference leaves a zip or an old doc static.
	AttachmentViewNone AttachmentViewKind = ""
	// AttachmentViewImage opens the fullscreen lightbox.
	AttachmentViewImage AttachmentViewKind = "image"
	// AttachmentViewText opens the text preview.
	AttachmentViewText AttachmentViewKind = "text"
)

// imageExtensions are the extensions that decode into a picture: the
// reference's image set plus the svg the catalog names (the thumbnail
// pipeline in the shells keeps its own decode list, which excludes svg).
var imageExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true, ".svg": true,
}

// textExtensions is the reference's text-like whitelist
// (media-preview.ts TEXT_LIKE_ATTACHMENT_EXTENSION), shared with the
// reference's Agent read authorization.
var textExtensions = map[string]bool{
	".cjs": true, ".conf": true, ".cpp": true, ".cs": true, ".css": true,
	".csv": true, ".go": true, ".h": true, ".hpp": true, ".html": true,
	".ini": true, ".java": true, ".js": true, ".json": true, ".jsx": true,
	".log": true, ".md": true, ".mjs": true, ".py": true, ".rs": true,
	".sh": true, ".sql": true, ".toml": true, ".ts": true, ".tsx": true,
	".txt": true, ".xml": true, ".yaml": true, ".yml": true,
}

// textApplicationMimeTypes are the application types the reference counts
// as text (media-preview.ts TEXT_LIKE_APPLICATION_MIME_TYPES).
var textApplicationMimeTypes = map[string]bool{
	"application/json":       true,
	"application/xml":        true,
	"application/yaml":       true,
	"application/x-yaml":     true,
	"application/javascript": true,
	"application/x-sh":       true,
	"application/sql":        true,
	"application/toml":       true,
}

// NormalizeMime strips a MIME's parameters and lowercases it, as the
// reference's normalizeMimeType does before every comparison.
func NormalizeMime(mimeType string) string {
	mime := mimeType
	if i := strings.Index(mime, ";"); i >= 0 {
		mime = mime[:i]
	}
	return strings.ToLower(strings.TrimSpace(mime))
}

// isTextLikeAttachment reports whether a name and MIME name a text file, by
// the reference's isTextLikeAttachmentFile: a text MIME, or the whitelist's
// extension.
func isTextLikeAttachment(name, mime string) bool {
	if normalized := NormalizeMime(mime); normalized != "" {
		if strings.HasPrefix(normalized, "text/") || textApplicationMimeTypes[normalized] {
			return true
		}
	}
	return textExtensions[strings.ToLower(filepath.Ext(name))]
}

// isImageAttachment reports whether a name and MIME name a picture the
// lightbox decodes: the reference's image/* MIME, or a known image
// extension for an attachment that carries no MIME yet, as a draft's pick
// does.
func isImageAttachment(name, mime string) bool {
	if normalized := NormalizeMime(mime); strings.HasPrefix(normalized, "image/") {
		return true
	}
	return imageExtensions[strings.ToLower(filepath.Ext(name))]
}

// AttachmentViewOf names the viewer an attachment opens, sorted the way the
// reference's resolveAttachmentSidePanePreviewKind sorts: a picture never
// enters the text viewers — it goes to the lightbox — and a text-like file
// goes to the text preview. Anything else is static.
func AttachmentViewOf(name, mimeType string) AttachmentViewKind {
	switch {
	case isImageAttachment(name, mimeType):
		return AttachmentViewImage
	case isTextLikeAttachment(name, mimeType):
		return AttachmentViewText
	default:
		return AttachmentViewNone
	}
}

// Text preview rules, the reference's PreviewPane bounds
// (lib/codeViewer.ts:28, attachmentReadSource.ts:31-36).
const (
	// TextPreviewLimit is how many bytes a text preview shows; the
	// reference reads a file slice of exactly this length.
	TextPreviewLimit = 512 << 10
	// BinarySniffBytes is the prefix a NUL byte marks binary in.
	BinarySniffBytes = 8 << 10
)

// TextPreviewState is what a text preview's rules concluded about a body.
type TextPreviewState uint8

const (
	// TextPreviewComplete is a body entirely within the limit.
	TextPreviewComplete TextPreviewState = iota
	// TextPreviewPartial is a body cut at its last newline within the
	// limit; the preview says it shows only the first 512 KB.
	TextPreviewPartial
	// TextPreviewTooLarge is a body past the limit whose first chunk
	// carries no newline: there is no honest partial read to show.
	TextPreviewTooLarge
	// TextPreviewBinary is a body whose first 8 KiB hold a NUL byte.
	TextPreviewBinary
	// TextPreviewEmpty is a body of no bytes.
	TextPreviewEmpty
)

// TextPreview is one text attachment's bounded body.
type TextPreview struct {
	Text  string
	State TextPreviewState
}

// TextPreviewOf applies the reference's preview rules to an attachment's
// bytes: a NUL in the sniffed prefix is binary, no bytes are empty, and a
// body past the limit cuts at its last newline — or, when that first chunk
// holds no newline at all, shows nothing rather than a dishonest page.
func TextPreviewOf(data []byte) TextPreview {
	switch {
	case len(data) == 0:
		return TextPreview{State: TextPreviewEmpty}
	case containsNul(data[:min(len(data), BinarySniffBytes)]):
		return TextPreview{State: TextPreviewBinary}
	}
	if len(data) <= TextPreviewLimit {
		return TextPreview{Text: string(data), State: TextPreviewComplete}
	}
	head := string(data[:TextPreviewLimit])
	if i := strings.LastIndex(head, "\n"); i >= 0 {
		return TextPreview{Text: head[:i+1], State: TextPreviewPartial}
	}
	// The reference keeps a single-line giant file unshown: a page without
	// its line break would lie about where the text ends.
	return TextPreview{State: TextPreviewTooLarge}
}

// containsNul reports whether bytes hold a NUL byte.
func containsNul(bytes []byte) bool {
	for _, b := range bytes {
		if b == 0 {
			return true
		}
	}
	return false
}

// InferAttachmentMime names the MIME an attachment's filename implies, the
// reference's inferAttachmentMimeType: a draft's chip carries no server
// classification until its first prompt uploads it.
func InferAttachmentMime(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".txt", ".log":
		return "text/plain"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

// BorderHoverColor is the hover step of a hairline border, the reference's
// border-hover token: 20% of the text color on light, 30% on dark
// (styles.css:309, 484).
func BorderHoverColor(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.Text.Alpha(0.3)
	}
	return t.Text.Alpha(0.2)
}
