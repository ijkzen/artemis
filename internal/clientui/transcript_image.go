package clientui

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// Image thumbnails in the transcript, measured from ZCode's attachment
// media grid (ConversationRowView.tsx) and MarkdownImage
// (image-thumbnail-gallery.tsx): prompt image attachments are 80×80 squares
// (size-20 rounded-xl) above the file chips; standalone Markdown images are
// capped at half the column width and 360 high (max-w-1/2 max-h-90), and a
// multi-image group shows 176-high thumbnails (h-44) or full-width 128-high
// rows on touch layouts (grid-cols-1 h-32).
const (
	PromptImageThumbSize         float32 = 80
	TranscriptImageMaxHeight     float32 = 360
	TranscriptImageGalleryHeight float32 = 176
	TranscriptImageMobileGallery float32 = 128
	TranscriptImageLoadingSquare float32 = 176
	TranscriptImageErrorWidth    float32 = 224
	TranscriptImageThumbRadius   float32 = 12

	imageThumbDecodeSide        int = 512
	maxThumbCacheEntries            = 128
	maxRawImageCacheBytes           = 32 << 20
	maxSingleImageCacheRawBytes     = 8 << 20
	failedThumbRetryAfter           = 5 * time.Second
)

// TranscriptImage names one image a transcript thumbnail or lightbox can
// load: a stored server attachment, a server-side workspace/session path, or
// a self-contained (data:) or remote (http/https) URL.
type TranscriptImage struct {
	AttachmentID string
	Path         string
	URL          string
	Name         string
	Alt          string
	Mime         string
}

// Key returns the stable cache identity for the image source.
func (im TranscriptImage) Key() string {
	switch {
	case im.AttachmentID != "":
		return "att:" + im.AttachmentID
	case strings.HasPrefix(strings.ToLower(im.URL), "data:"):
		sum := sha256.Sum256([]byte(im.URL))
		return "data:" + hex.EncodeToString(sum[:16])
	case im.URL != "":
		return "url:" + im.URL
	default:
		return "path:" + im.Path
	}
}

// TranscriptImageOfAttachment adapts a message attachment to the image
// viewer and thumbnail store model.
func TranscriptImageOfAttachment(att TranscriptAttachment) TranscriptImage {
	return TranscriptImage{AttachmentID: att.ID, Name: att.Name, Mime: att.Mime}
}

// ImageBytesFetcher loads the original image bytes for a TranscriptImage.
// It runs on a background goroutine and must respect MaxImagePreviewBytes.
type ImageBytesFetcher func(img TranscriptImage) ([]byte, error)

type imageThumbEntry struct {
	src      ui.ImageSource
	loading  bool
	failedAt time.Time
	raw      []byte
}

// ImageStore caches decoded, downscaled thumbnails for the transcript and
// keeps a bounded pool of recently fetched original bytes so opening the
// lightbox on an already-loaded thumbnail needs no second download. It is
// safe for concurrent use by the UI thread and loader goroutines.
type ImageStore struct {
	fetch ImageBytesFetcher

	mu       sync.Mutex
	entries  map[string]*imageThumbEntry
	order    []string
	rawBytes int
}

// NewImageStore builds a thumbnail cache backed by fetch.
func NewImageStore(fetch ImageBytesFetcher) *ImageStore {
	return &ImageStore{fetch: fetch, entries: make(map[string]*imageThumbEntry)}
}

// Thumb returns the cached thumbnail and whether the last load failed.
// (nil, false) means loading is still in flight; the first call for a key
// starts the background fetch, and invalidate (usually
// c.Services().Invalidate) repaints the window when the decode lands.
func (s *ImageStore) Thumb(img TranscriptImage, invalidate func()) (ui.ImageSource, bool) {
	if s == nil || s.fetch == nil {
		return nil, false
	}
	key := img.Key()

	s.mu.Lock()
	if entry, ok := s.entries[key]; ok {
		if entry.src != nil {
			s.mu.Unlock()
			return entry.src, false
		}
		if entry.loading {
			s.mu.Unlock()
			return nil, false
		}
		if !entry.failedAt.IsZero() && time.Since(entry.failedAt) < failedThumbRetryAfter {
			s.mu.Unlock()
			return nil, true
		}
		// A stale failure retries so a reconnect or a late upload can recover.
		delete(s.entries, key)
		s.removeOrderKeyLocked(key)
	}
	entry := &imageThumbEntry{loading: true}
	s.entries[key] = entry
	s.mu.Unlock()

	go func() {
		data, err := s.fetch(img)
		var src ui.ImageSource
		if err == nil {
			src, err = decodeThumbnailSource(data)
		}
		s.mu.Lock()
		if current, ok := s.entries[key]; ok && current == entry {
			entry.loading = false
			if err != nil || src == nil {
				entry.failedAt = time.Now()
			} else {
				entry.src = src
				s.order = append(s.order, key)
				if len(data) <= maxSingleImageCacheRawBytes {
					entry.raw = data
					s.rawBytes += len(data)
					s.trimRawLocked()
				}
			}
			s.evictLocked()
		}
		s.mu.Unlock()
		if invalidate != nil {
			invalidate()
		}
	}()

	return nil, false
}

// CachedBytes returns the original bytes fetched for img's thumbnail when
// they are still retained in the bounded raw-byte cache.
func (s *ImageStore) CachedBytes(img TranscriptImage) []byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry := s.entries[img.Key()]; entry != nil {
		return entry.raw
	}
	return nil
}

func (s *ImageStore) removeOrderKeyLocked(key string) {
	for i, k := range s.order {
		if k == key {
			s.order = append(s.order[:i], s.order[i+1:]...)
			return
		}
	}
}

func (s *ImageStore) trimRawLocked() {
	for _, key := range s.order {
		if s.rawBytes <= maxRawImageCacheBytes {
			return
		}
		if entry := s.entries[key]; entry != nil && len(entry.raw) > 0 {
			s.rawBytes -= len(entry.raw)
			entry.raw = nil
		}
	}
}

func (s *ImageStore) evictLocked() {
	for len(s.order) > maxThumbCacheEntries {
		key := s.order[0]
		s.order = s.order[1:]
		if entry, ok := s.entries[key]; ok && !entry.loading {
			s.rawBytes -= len(entry.raw)
			delete(s.entries, key)
		}
	}
}

func decodeThumbnailSource(data []byte) (ui.ImageSource, error) {
	if bitmap, err := ui.DecodeBitmapScaled(data, imageThumbDecodeSide); err == nil {
		return bitmap, nil
	}
	if svg, err := ui.ParseSVG(data); err == nil {
		return svg, nil
	}
	_, err := ui.DecodeImage(data)
	return nil, err
}

// markdownImageSegment is either a run of Markdown source (Text) or a group
// of images that render as one thumbnail row/gallery (Images).
type markdownImageSegment struct {
	Text   string
	Images []TranscriptImage
}

type markdownImageSpan struct {
	start int
	end   int
	image TranscriptImage
}

// splitMarkdownImages splits Markdown into text runs and image groups using
// MyGo's CommonMark parser, so image syntax inside code fences or inline code
// is never mistaken for a picture. Images separated only by whitespace (or
// blockquote line markers) merge into one gallery, matching ZCode's
// normalizeConsecutiveMarkdownImageBlocks.
func splitMarkdownImages(src string, ext parser.Extensions, streaming bool) []markdownImageSegment {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	if ext == 0 {
		ext = parser.Default
	}
	doc := parser.New(ext)
	doc.SetStreaming(streaming)
	doc.Set(src)

	var spans []markdownImageSpan
	for i := 1; i < doc.Len(); i++ {
		if doc.Block(i).Kind != parser.Paragraph {
			continue
		}
		in := doc.Inlines(i)
		for k := 0; k < len(in); k = in[k].Next {
			n := in[k]
			if n.Kind != parser.Image || n.Pending || n.Dest == "" || n.End <= n.Start {
				continue
			}
			alt := parser.PlainText(in[k+1 : n.Next])
			if img, ok := ParseImageSource(n.Dest, alt); ok {
				spans = append(spans, markdownImageSpan{start: n.Start, end: n.End, image: img})
			}
		}
	}
	if len(spans) == 0 {
		return []markdownImageSegment{{Text: src}}
	}

	var segs []markdownImageSegment
	cursor := 0
	addText := func(gap string) {
		if strings.TrimSpace(gap) == "" {
			gap = strings.Trim(gap, " \t\r\n")
			if gap != "" && len(segs) > 0 && len(segs[len(segs)-1].Images) == 0 {
				segs[len(segs)-1].Text += gap
			}
			return
		}
		segs = append(segs, markdownImageSegment{Text: gap})
	}

	for _, span := range spans {
		if span.start < cursor {
			continue
		}
		gap := src[cursor:span.start]
		if len(segs) > 0 && len(segs[len(segs)-1].Images) > 0 && isImageGap(gap) {
			segs[len(segs)-1].Images = append(segs[len(segs)-1].Images, span.image)
			cursor = span.end
			continue
		}
		addText(gap)
		segs = append(segs, markdownImageSegment{Images: []TranscriptImage{span.image}})
		cursor = span.end
	}
	addText(src[cursor:])
	out := segs[:0]
	for _, seg := range segs {
		if len(seg.Images) > 0 || strings.TrimSpace(seg.Text) != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isImageGap(gap string) bool {
	return strings.TrimSpace(gap) == "" || strings.Trim(gap, " \t\r\n>") == ""
}

// transcriptAssistantMarkdown renders an assistant text row: pure Markdown
// keeps the exact markdown.View/Stream path, while Markdown containing
// images interleaves the Markdown runs with clickable thumbnail groups.
func transcriptAssistantMarkdown(c *ui.Context, row TranscriptRow, o TranscriptOptions) {
	if strings.TrimSpace(row.Text) == "" {
		return
	}
	ext := parser.Extensions(0)
	if o.Markdown != nil {
		ext = o.Markdown.Extensions
	}
	segs := splitMarkdownImages(row.Text, ext, row.Streaming)
	if len(segs) == 0 {
		return
	}
	if len(segs) == 1 && len(segs[0].Images) == 0 {
		if row.Streaming {
			markdown.Stream(c, segs[0].Text, o.Markdown)
		} else {
			markdown.View(c, segs[0].Text, o.Markdown)
		}
		return
	}
	column := ui.Column(c.Key("md-images-" + row.ID)).FillWidth()
	column.Children(func() {
		for i, seg := range segs {
			idx, segment := i, seg
			part := ui.Column(c.Key("mdseg-" + row.ID + "-" + strconv.Itoa(idx))).FillWidth()
			part.Children(func() {
				if len(segment.Images) > 0 {
					gallery := TranscriptImageGallery(c, "mdgallery-"+row.ID+"-"+strconv.Itoa(idx), segment.Images, o)
					gallery.Margin(Space16, 0)
					return
				}
				if row.Streaming && idx == len(segs)-1 {
					markdown.Stream(c, segment.Text, o.Markdown)
				} else {
					markdown.View(c, segment.Text, o.Markdown)
				}
			})
		}
	})
}

type imageThumbLayout uint8

const (
	thumbLayoutPrompt imageThumbLayout = iota
	thumbLayoutSingle
	thumbLayoutGallery
	thumbLayoutMobileGallery
)

// TranscriptImageGallery renders one image or a group of images as
// clickable thumbnails. Clicking an item calls OnOpenImage with the group's
// gallery and the clicked index.
func TranscriptImageGallery(c *ui.Context, key string, images []TranscriptImage, o TranscriptOptions) ui.Element {
	mobileGallery := len(images) > 1 && o.Density == DensityComfortable
	layout := thumbLayoutSingle
	if mobileGallery {
		layout = thumbLayoutMobileGallery
	} else if len(images) > 1 {
		layout = thumbLayoutGallery
	}
	// outer is FillWidth and independent of the thumbnails' widths; reading
	// the inner row's width would feed child widths back into maxW.
	outer := ui.Column(c.Key(key)).FillWidth()
	outer.Children(func() {
		var holder ui.Element
		if mobileGallery {
			holder = ui.Column(c.Key(key + "-row")).FillWidth().Gap(Space8)
		} else {
			holder = ui.Row(c.Key(key + "-row")).Wrap().Gap(Space8).AlignItems(ui.Start)
			if len(images) == 1 {
				holder.AlignSelf(ui.Start)
			}
		}
		holder.Children(func() {
			avail := outer.Bounds().W
			if avail <= 0 {
				winW, _ := c.Size()
				avail = winW - 2*TranscriptInset
				if avail > UserBubbleMaxWidth*2 {
					avail = UserBubbleMaxWidth * 2
				}
			}
			if avail <= 0 {
				avail = 480
			}
			maxW := avail
			if len(images) == 1 {
				maxW = avail * 0.5
			}
			if maxW < PromptImageThumbSize {
				maxW = min(avail, PromptImageThumbSize*2)
			}
			for i, img := range images {
				itemKey := key + "-" + strconv.Itoa(i)
				label := msg(c, "attachment.openImage", nil)
				index := i
				group := append([]TranscriptImage(nil), images...)
				imageThumbButton(c, itemKey, img, maxW, layout, label, o, func() {
					if o.OnOpenImage != nil {
						o.OnOpenImage(group, index)
					}
				})
			}
		})
	})
	return outer
}

func imageThumbButton(c *ui.Context, key string, img TranscriptImage, maxW float32, layout imageThumbLayout, label string, o TranscriptOptions, onClick func()) {
	t := c.Theme()
	var src ui.ImageSource
	failed := false
	if o.Images != nil {
		src, failed = o.Images.Thumb(img, c.Services().Invalidate)
	}

	fillW := false
	fit := ui.Contain
	boxW, boxH := TranscriptImageLoadingSquare, TranscriptImageLoadingSquare
	switch layout {
	case thumbLayoutPrompt:
		boxW, boxH = PromptImageThumbSize, PromptImageThumbSize
		fit = ui.Cover
	case thumbLayoutMobileGallery:
		boxW, boxH = 0, TranscriptImageMobileGallery
		fillW = true
		fit = ui.Cover
	case thumbLayoutGallery:
		boxH = TranscriptImageGalleryHeight
		boxW = boxH
		if src != nil {
			iw, ih := ui.ImageSize(src)
			if iw > 0 && ih > 0 {
				boxW = boxH * (iw / ih)
			}
			if boxW > maxW {
				boxH = boxH * (maxW / boxW)
				boxW = maxW
			}
		}
		boxW = max(boxW, 48)
	default: // thumbLayoutSingle
		if src != nil {
			iw, ih := ui.ImageSize(src)
			if iw <= 0 || ih <= 0 {
				iw, ih = TranscriptImageLoadingSquare, TranscriptImageLoadingSquare
			}
			scale := min(maxW/iw, TranscriptImageMaxHeight/ih, 1)
			boxW, boxH = max(iw*scale, 48), max(ih*scale, 48)
		} else if failed {
			boxW, boxH = min(TranscriptImageErrorWidth, maxW), min(TranscriptImageGalleryHeight, maxW)
			boxW = max(boxW, PromptImageThumbSize)
		} else if boxW > maxW {
			boxW = maxW
			boxH = boxW
		}
	}

	btn := ui.ButtonBase(c.Key(key)).Label(label).Cursor(ui.CursorZoomIn).
		Padding(0).Radius(TranscriptImageThumbRadius).Background(t.Surface).
		BorderWidth(1).BorderColor(t.Border).Clip()
	if fillW {
		btn.FillWidth()
	} else {
		btn.Width(boxW)
	}
	btn.Height(boxH)
	switch {
	case btn.Pressed():
		btn.Background(t.SurfacePressed)
	case btn.Hovered():
		btn.Background(t.SurfaceHover)
		btn.BorderColor(BorderHoverColor(t))
	}
	if img.Name != "" {
		Tooltip(c, btn, img.Name)
	}
	btn.Children(func() {
		if src != nil {
			imgEl := ui.Image(c, src).Fit(fit).Label(img.Alt)
			if fillW {
				imgEl.FillWidth().Height(boxH)
			} else {
				imgEl.Fill()
			}
			return
		}
		row := ui.Row(c).Fill().Justify(ui.Center).AlignItems(ui.Center)
		row.Children(func() {
			ui.Icon(c, icons.Image).FontSize(20).TextColor(t.TextMuted)
		})
	})
	if btn.Clicked() && onClick != nil {
		onClick()
	}
}

// transcriptImageAttachments splits a message's attachments into image
// attachments (rendered as thumbnails) and the remaining file attachments
// (rendered as chips).
func transcriptImageAttachments(attachments []TranscriptAttachment) (images []TranscriptAttachment, others []TranscriptAttachment) {
	for _, att := range attachments {
		if AttachmentViewOf(att.Name, att.Mime) == AttachmentViewImage {
			images = append(images, att)
		} else {
			others = append(others, att)
		}
	}
	return images, others
}

// transcriptAttachmentThumb renders one message image attachment's square
// thumbnail and opens its lightbox through OnOpenAttachment on click.
func transcriptAttachmentThumb(c *ui.Context, key string, rowID string, att TranscriptAttachment, o TranscriptOptions) {
	img := TranscriptImageOfAttachment(att)
	label := msg(c, "attachment.openImage", nil)
	imageThumbButton(c, key, img, PromptImageThumbSize, thumbLayoutPrompt, label, o, func() {
		if o.OnOpenAttachment != nil {
			o.OnOpenAttachment(rowID, att)
		}
	})
}
