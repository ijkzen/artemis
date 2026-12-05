// Package lower converts prepared attachment parts into the content shapes
// the three provider wire protocols accept. It is the single place where the
// attachment delivery matrix lives; adapters call it instead of re-encoding
// the rules.
package lower

import (
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/provider"
)

// ChatPart is one OpenAI Chat content part.
type ChatPart struct {
	Type     string     `json:"type"`
	Text     string     `json:"text,omitempty"`
	ImageURL *ChatImage `json:"image_url,omitempty"`
}

// ChatImage is the Chat image payload.
type ChatImage struct {
	URL string `json:"url"`
}

// ResponsesPart is one OpenAI Responses content part.
type ResponsesPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
}

// AnthropicPart is one Anthropic Messages content block.
type AnthropicPart struct {
	Type   string           `json:"type"`
	Text   string           `json:"text,omitempty"`
	Source *AnthropicSource `json:"source,omitempty"`
}

// AnthropicSource is a base64 media source.
type AnthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

// Chat lowers parts for the OpenAI-compatible Chat protocol. PDFs and
// binaries become labeled placeholders.
func Chat(parts []provider.ContentPart) []ChatPart {
	out := make([]ChatPart, 0, len(parts))
	textBudget := messageTextBudget()
	omitted := false
	for _, part := range parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			text, ok := inlineText(part, &textBudget)
			if ok {
				out = append(out, ChatPart{Type: "text", Text: text})
			} else {
				omitted = true
			}
		case provider.ContentImage:
			out = append(out, ChatPart{Type: "image_url", ImageURL: &ChatImage{
				URL: dataURL(part.MIME, part.Data),
			}})
		case provider.ContentPDF, provider.ContentBinary:
			out = append(out, ChatPart{Type: "text", Text: Placeholder(part)})
		default:
			out = append(out, ChatPart{Type: "text", Text: Placeholder(part)})
		}
	}
	if omitted {
		out = append(out, ChatPart{Type: "text", Text: messageTruncation})
	}
	return out
}

// Responses lowers parts for the OpenAI Responses protocol.
func Responses(parts []provider.ContentPart) []ResponsesPart {
	out := make([]ResponsesPart, 0, len(parts))
	textBudget := messageTextBudget()
	omitted := false
	for _, part := range parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			text, ok := inlineText(part, &textBudget)
			if ok {
				out = append(out, ResponsesPart{Type: "input_text", Text: text})
			} else {
				omitted = true
			}
		case provider.ContentImage:
			out = append(out, ResponsesPart{Type: "input_image", ImageURL: dataURL(part.MIME, part.Data)})
		case provider.ContentPDF:
			out = append(out, ResponsesPart{
				Type:     "input_file",
				Filename: part.Filename,
				FileData: base64.StdEncoding.EncodeToString(part.Data),
			})
		case provider.ContentBinary:
			out = append(out, ResponsesPart{Type: "input_text", Text: Placeholder(part)})
		default:
			out = append(out, ResponsesPart{Type: "input_text", Text: Placeholder(part)})
		}
	}
	if omitted {
		out = append(out, ResponsesPart{Type: "input_text", Text: messageTruncation})
	}
	return out
}

// Anthropic lowers parts for the Anthropic Messages protocol.
func Anthropic(parts []provider.ContentPart) []AnthropicPart {
	out := make([]AnthropicPart, 0, len(parts))
	textBudget := messageTextBudget()
	omitted := false
	for _, part := range parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			text, ok := inlineText(part, &textBudget)
			if ok {
				out = append(out, AnthropicPart{Type: "text", Text: text})
			} else {
				omitted = true
			}
		case provider.ContentImage:
			out = append(out, AnthropicPart{Type: "image", Source: &AnthropicSource{
				Type:      "base64",
				MediaType: part.MIME,
				Data:      base64.StdEncoding.EncodeToString(part.Data),
			}})
		case provider.ContentPDF:
			out = append(out, AnthropicPart{Type: "document", Source: &AnthropicSource{
				Type:      "base64",
				MediaType: media.MIMEPDF,
				Data:      base64.StdEncoding.EncodeToString(part.Data),
			}})
		case provider.ContentBinary:
			out = append(out, AnthropicPart{Type: "text", Text: Placeholder(part)})
		default:
			out = append(out, AnthropicPart{Type: "text", Text: Placeholder(part)})
		}
	}
	if omitted {
		out = append(out, AnthropicPart{Type: "text", Text: messageTruncation})
	}
	return out
}

// messageTruncation marks text the per-message cap did not fit. Its length is
// reserved from the budget, so the marker itself never exceeds the cap.
const messageTruncation = "[truncated: inline text limit reached]"

// messageTextBudget is the text budget after reserving room for the
// truncation marker.
func messageTextBudget() int {
	return media.MaxInlineMessageTextBytes - len(messageTruncation)
}

// Placeholder is the labeled substitution for content the protocol cannot
// carry. An attachment is never silently dropped.
func Placeholder(part provider.ContentPart) string {
	name := part.Filename
	if name == "" {
		name = "attachment"
	}
	mime := part.MIME
	if mime == "" {
		mime = media.MIMEOctetStream
	}
	return fmt.Sprintf("[Attached file: %s (%s, %s) — content not available to this model]",
		name, mime, formatSize(part.Size))
}

// inlineText renders one text attachment with its filename header and applies
// the per-attachment and per-message caps. The header and truncation marker
// count against the cap, so the inlined text never exceeds it. It returns
// false when the message budget is exhausted, so the caller emits nothing
// rather than an empty part.
func inlineText(part provider.ContentPart, budget *int) (string, bool) {
	if *budget <= 0 {
		return "", false
	}
	limit := media.MaxInlineTextBytes
	if *budget < limit {
		limit = *budget
	}
	header := "--- " + part.Filename + " ---\n"
	const marker = "\n[truncated]"
	available := limit - len(header) - len(marker)
	if available <= 0 {
		// The budget is smaller than the framing: emit what fits.
		text := truncate(header+part.Text, limit)
		*budget -= len(text)
		return text, len(text) > 0
	}
	body := truncate(part.Text, available)
	text := header + body
	if len(body) < len(part.Text) {
		text += marker
	}
	*budget -= len(text)
	return text, true
}

// truncate cuts s to at most limit bytes without splitting a rune.
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// dataURL renders inline media for protocols that accept a data URL.
func dataURL(mime string, data []byte) string {
	if mime == "" {
		mime = media.MIMEOctetStream
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// formatSize renders a byte count for the placeholder.
func formatSize(size int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
	)
	switch {
	case size >= mib:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(size)/mib), ".0") + " MiB"
	case size >= kib:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(size)/kib), ".0") + " KiB"
	default:
		return fmt.Sprintf("%d bytes", size)
	}
}
