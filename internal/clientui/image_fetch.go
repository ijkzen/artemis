package clientui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// MaxImagePreviewBytes bounds one image fetched for a thumbnail or the
// lightbox, matching the server's attachment and media endpoints' 20 MiB
// ceiling so neither UI shell buffers an unbounded response.
const MaxImagePreviewBytes = 20 << 20

var imageHTTPClient = &http.Client{
	Transport: http.DefaultTransport.(*http.Transport).Clone(),
	Timeout:   imageFetchTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("image redirect limit reached")
		}
		scheme := strings.ToLower(req.URL.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("unsupported image redirect scheme %q", scheme)
		}
		return nil
	},
}

const imageFetchTimeout = 30 * time.Second

// FetchRemoteImage downloads an http(s) image through the platform proxy
// environment without attaching any server credentials, bounded to 20 MiB.
func FetchRemoteImage(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build image request: %w", err)
	}
	req.Header.Set("Accept", "image/*,*/*;q=0.8")
	resp, err := imageHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("image download status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxImagePreviewBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	if len(data) > MaxImagePreviewBytes {
		return nil, fmt.Errorf("image exceeds %d bytes", MaxImagePreviewBytes)
	}
	return data, nil
}

// DecodeDataImageURL decodes a data:image/... URL (base64 or percent-encoded),
// bounded to MaxImagePreviewBytes before allocating the decoded buffer.
func DecodeDataImageURL(rawURL string) ([]byte, error) {
	comma := strings.IndexByte(rawURL, ',')
	if comma < 0 || !strings.HasPrefix(strings.ToLower(rawURL[:comma]), "data:image/") {
		return nil, fmt.Errorf("invalid image data URL")
	}
	meta, body := rawURL[:comma], rawURL[comma+1:]
	if strings.HasSuffix(strings.ToLower(meta), ";base64") || strings.Contains(strings.ToLower(meta), ";base64;") {
		// Base64 inflates bytes by 4/3; reject oversized encodings up front.
		if len(body) > MaxImagePreviewBytes*2 {
			return nil, fmt.Errorf("image data URL exceeds bound")
		}
		data, err := base64.StdEncoding.DecodeString(body)
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(body)
		}
		if err != nil {
			return nil, fmt.Errorf("decode base64 image: %w", err)
		}
		if len(data) > MaxImagePreviewBytes {
			return nil, fmt.Errorf("image exceeds %d bytes", MaxImagePreviewBytes)
		}
		return data, nil
	}
	decoded, err := url.PathUnescape(body)
	if err != nil {
		return nil, fmt.Errorf("unescape image data URL: %w", err)
	}
	if len(decoded) > MaxImagePreviewBytes {
		return nil, fmt.Errorf("image exceeds %d bytes", MaxImagePreviewBytes)
	}
	return []byte(decoded), nil
}

// ParseImageSource converts one Markdown image destination into a
// TranscriptImage the shells know how to load. Supported sources are
// attachment:// URIs, /api/v1/attachments/{id} URLs, http(s) URLs, data:image
// URLs, file:// URLs, and schemeless local or workspace-relative paths.
func ParseImageSource(dest, alt string) (TranscriptImage, bool) {
	s := strings.TrimSpace(dest)
	if s == "" {
		return TranscriptImage{}, false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "attachment:") {
		id := strings.TrimLeft(s[len("attachment:"):], "/")
		if cut := strings.IndexAny(id, "?#"); cut >= 0 {
			id = id[:cut]
		}
		if id == "" {
			return TranscriptImage{}, false
		}
		return TranscriptImage{AttachmentID: id, Name: attachmentDisplayName(alt, id)}, true
	}
	if marker := "/api/v1/attachments/"; strings.Contains(s, marker) {
		id := s[strings.Index(s, marker)+len(marker):]
		if cut := strings.IndexAny(id, "?#/"); cut >= 0 {
			id = id[:cut]
		}
		if id != "" {
			return TranscriptImage{AttachmentID: id, Name: attachmentDisplayName(alt, id)}, true
		}
	}

	switch {
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		name := alt
		if u, err := url.Parse(s); err == nil {
			base := path.Base(u.Path)
			if base != "" && base != "." && base != "/" {
				if name == "" {
					name = base
				}
			}
		}
		return TranscriptImage{URL: s, Name: attachmentDisplayName(name, "image"), Alt: alt}, true
	case strings.HasPrefix(lower, "data:"):
		if !strings.HasPrefix(lower, "data:image/") {
			return TranscriptImage{}, false
		}
		return TranscriptImage{URL: s, Name: attachmentDisplayName(alt, "image")}, true
	case strings.HasPrefix(lower, "file:"):
		u, err := url.Parse(s)
		if err != nil || u.Path == "" {
			return TranscriptImage{}, false
		}
		p := u.Path
		// file:///C:/x.png parses to /C:/x.png on Windows.
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return TranscriptImage{Path: filepath.FromSlash(p), Name: attachmentDisplayName(filepath.Base(p), alt)}, true
	}

	// Reject other URL schemes (javascript:, mailto:, tel:, custom handlers)
	// while leaving Windows drive paths such as C:/a.png on the path branch.
	if colon := strings.IndexByte(s, ':'); colon > 0 && hasSchemePrefix(s[:colon]) {
		isDrive := colon == 1 && len(s) > 2 && (s[2] == '/' || s[2] == '\\')
		if !isDrive {
			return TranscriptImage{}, false
		}
	}
	if strings.HasPrefix(s, "#") {
		return TranscriptImage{}, false
	}
	p := s
	if unescaped, err := url.PathUnescape(p); err == nil {
		p = unescaped
	}
	if strings.ContainsRune(p, '\x00') {
		return TranscriptImage{}, false
	}
	name := path.Base(strings.ReplaceAll(p, "\\", "/"))
	return TranscriptImage{Path: p, Name: attachmentDisplayName(name, alt)}, true
}

func attachmentDisplayName(name, fallback string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return fallback
}

// ReadLocalImageFile reads a local image path bounded to MaxImagePreviewBytes
// and refuses non-regular files.
func ReadLocalImageFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open local image: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("local image is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxImagePreviewBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read local image: %w", err)
	}
	if len(data) > MaxImagePreviewBytes {
		return nil, fmt.Errorf("image exceeds %d bytes", MaxImagePreviewBytes)
	}
	return data, nil
}

// ImageSourceLoader loads a TranscriptImage's bytes through the callbacks
// the shell supplies for its server connection, with optional local file
// fallback for absolute paths on desktop.
type ImageSourceLoader struct {
	Attachment         func(id string) ([]byte, error)
	Workspace          func(path string) ([]byte, error)
	AllowLocalFileRead bool
}

// Load resolves img's source without holding a reference to the active
// session beyond each callback invocation.
func (l ImageSourceLoader) Load(img TranscriptImage) ([]byte, error) {
	if img.AttachmentID != "" && l.Attachment != nil {
		return l.Attachment(img.AttachmentID)
	}
	raw := img.URL
	if raw == "" {
		raw = img.Path
	}
	if raw == "" {
		return nil, fmt.Errorf("image carries no source")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		return DecodeDataImageURL(raw)
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		// An /api/v1/attachments/{id} URL points at an attachment on the
		// session's server; read it with the connection's credentials
		// rather than an unauthenticated remote fetch.
		if parsed, ok := ParseImageSource(raw, ""); ok && parsed.AttachmentID != "" && l.Attachment != nil {
			return l.Attachment(parsed.AttachmentID)
		}
		return FetchRemoteImage(context.Background(), raw)
	}
	if strings.HasPrefix(lower, "attachment:") || strings.Contains(raw, "/api/v1/attachments/") {
		if parsed, ok := ParseImageSource(raw, ""); ok && parsed.AttachmentID != "" && l.Attachment != nil {
			return l.Attachment(parsed.AttachmentID)
		}
	}
	p := img.Path
	if strings.HasPrefix(lower, "file:") {
		if parsed, ok := ParseImageSource(raw, ""); ok {
			p = parsed.Path
		}
	} else if p == "" {
		p = raw
	}
	if p != "" {
		if l.Workspace != nil {
			if data, err := l.Workspace(p); err == nil {
				return data, nil
			}
		}
		if l.AllowLocalFileRead && filepath.IsAbs(p) {
			if data, err := ReadLocalImageFile(p); err == nil {
				return data, nil
			}
		}
	}
	return nil, fmt.Errorf("image could not be loaded")
}

func hasSchemePrefix(prefix string) bool {
	if prefix == "" || !isSchemeAlpha(prefix[0]) {
		return false
	}
	for i := 1; i < len(prefix); i++ {
		if !isSchemeByte(prefix[i]) {
			return false
		}
	}
	return true
}

func isSchemeAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isSchemeByte(c byte) bool {
	return isSchemeAlpha(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
}
