package tool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// Read limits from the core-tool contract.
const (
	maxReadLines     = 2000
	maxReadBytes     = 50 * 1024
	maxReadLineRunes = 2000
	// maxLineCapture bounds one line's in-memory copy. 2,000 four-byte runes
	// need 8 KiB; the extra remainder is headroom for the clamp marker.
	maxLineCapture = 16 * 1024
	maxPathLen     = 4 * 1024
	mediaHeadBytes = 8 * 1024
)

// errBinaryContent marks a line whose bytes are not valid UTF-8 text.
var errBinaryContent = errors.New("tool: content is not UTF-8 text")

// Read is the read tool: line-numbered paged text, directory listings, and
// typed refusals for binary and non-UTF-8 files.
type Read struct{}

// Name implements Tool.
func (*Read) Name() string { return "read" }

// Description implements Tool.
func (*Read) Description() string {
	return "Read a file or directory. Text files are returned with a line-number " +
		"prefix; never include that prefix in oldString or newString. Images and " +
		"PDFs are returned as attachments; other binary content is refused. offset " +
		"is a 1-based line or directory entry; limit defaults to 2000."
}

// InputSchema implements Tool.
func (*Read) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "path":   {"type": "string", "minLength": 1, "description": "File or directory to read, resolved against the session directory. Absolute paths and a leading ~ are accepted."},
    "offset": {"type": "integer", "minimum": 1, "description": "1-based line or directory entry to start at."},
    "limit":  {"type": "integer", "minimum": 1, "description": "Maximum lines or entries; above 2000 is clamped to 2000."}
  },
  "required": ["path"]
}`)
}

type readInput struct {
	Path   string `json:"path"`
	Offset *int   `json:"offset"`
	Limit  *int   `json:"limit"`
}

// parseReadInput decodes the strict input shape.
func parseReadInput(input json.RawMessage) (readInput, *Error) {
	var in readInput
	if len(input) == 0 {
		return in, invalidInput("read", "input must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return in, invalidInput("read", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return in, invalidInput("read", "unexpected trailing data")
	}
	switch {
	case in.Path == "":
		return in, invalidInput("read", "path is required")
	case len(in.Path) > maxPathLen:
		return in, invalidInput("read", "path is longer than %d bytes", maxPathLen)
	case strings.ContainsRune(in.Path, 0):
		return in, invalidInput("read", "path contains a NUL byte")
	}
	if in.Offset != nil && *in.Offset < 1 {
		return in, invalidInput("read", "offset must be at least 1")
	}
	if in.Limit != nil && *in.Limit < 1 {
		return in, invalidInput("read", "limit must be at least 1")
	}
	return in, nil
}

// Prepare implements Tool. It resolves the path and builds the permission
// checks; the file is opened only after every check allows the call.
func (r *Read) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	in, inputErr := parseReadInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The read tool has no session context."}
	}

	target, err := env.Jail.Resolve(in.Path)
	if err != nil {
		return nil, &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("Invalid path %s: %v", in.Path, err),
			Metadata: pathMetadata(in.Path),
		}
	}
	display := in.Path
	// macOS stores names decomposed while a model emits precomposed text. A
	// unique canonical sibling is retried before the permission check, so the
	// checks target the file that will actually be read. External paths are
	// not retried here: listing their directory is itself gated.
	if !target.Exists && !target.External {
		if alternate, alternateDisplay, ok := alternateSibling(target, display); ok {
			target, display = alternate, alternateDisplay
		}
	}

	checks := pathPermissionChecks(env, target, permission.ActionRead)

	kind := "file"
	if target.Exists && target.IsDir {
		kind = "directory"
	}
	// The approval metadata carries the exact canonical path; the tool-call
	// input carries the display form.
	metadata, err := json.Marshal(map[string]string{"path": target.Canonical, "kind": kind})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The read tool could not encode its metadata."}
	}

	return &Plan{
		Checks:   checks,
		Metadata: metadata,
		Run: func(ctx context.Context) (*Result, error) {
			return readTarget(ctx, env, target, display, in)
		},
	}, nil
}

// readTarget opens one resolved target and reads it.
func readTarget(ctx context.Context, env *Env, target *pathjail.Target, display string, in readInput) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Check the type before opening: opening a FIFO read-only blocks until a
	// writer appears. Lstat never opens the final component.
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return readMissing(target, display)
		}
		return nil, openError(display, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}

	file, opened, err := target.Open()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return readMissing(target, display)
		}
		return nil, openError(display, err)
	}
	defer func() { _ = file.Close() }()

	// The type check and the open happen through two Root handles. A file
	// replaced in between is a different file than the one resolved and
	// checked; fail closed rather than read it.
	if !os.SameFile(info, opened) {
		return nil, &Error{
			Type:     "file_changed",
			Message:  fmt.Sprintf("%s changed while it was being opened. Read it again.", display),
			Metadata: pathMetadata(display),
		}
	}

	if opened.IsDir() {
		return readDirectory(ctx, file, target, display, in)
	}
	if !opened.Mode().IsRegular() {
		return nil, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}
	return readFile(ctx, env, file, opened, target, display, in)
}

// readMissing reports a path that does not exist with similar siblings.
func readMissing(target *pathjail.Target, display string) (*Result, error) {
	suggestions := siblingSuggestions(target, filepath.Base(display))
	message := "File not found: " + display
	for _, suggestion := range suggestions {
		message += "\nDid you mean " + suggestion + "?"
	}
	return nil, &Error{
		Type:     "file_not_found",
		Message:  message,
		Metadata: pathMetadata(display),
	}
}

// alternateSibling finds a unique sibling whose name is canonically
// equivalent to the requested one. macOS file names are commonly stored
// decomposed (NFD) while a model emits precomposed text (NFC).
func alternateSibling(target *pathjail.Target, display string) (*pathjail.Target, string, bool) {
	if runtime.GOOS != "darwin" {
		return nil, "", false
	}
	parent, err := target.Parent()
	if err != nil {
		return nil, "", false
	}
	entries, err := parent.ReadDir()
	if err != nil {
		return nil, "", false
	}
	base := filepath.Base(target.Canonical)
	want := norm.NFC.String(base)

	var canonicalMatches, foldedMatches []pathjail.DirEntry
	for _, entry := range entries {
		if norm.NFC.String(entry.Name) == want {
			canonicalMatches = append(canonicalMatches, entry)
			continue
		}
		if strings.EqualFold(entry.Name, base) {
			foldedMatches = append(foldedMatches, entry)
		}
	}
	match := canonicalMatches
	if len(match) != 1 {
		match = foldedMatches
	}
	if len(match) != 1 {
		return nil, "", false
	}
	alternate, err := parent.Sibling(match[0].Name)
	if err != nil {
		return nil, "", false
	}
	alternateDisplay := filepath.Join(filepath.Dir(display), match[0].Name)
	if filepath.Dir(display) == "." {
		alternateDisplay = match[0].Name
	}
	return alternate, alternateDisplay, true
}

// siblingSuggestions lists up to three sibling names containing, or
// contained by, the requested basename.
func siblingSuggestions(target *pathjail.Target, base string) []string {
	parent, err := target.Parent()
	if err != nil {
		return nil
	}
	entries, err := parent.ReadDir()
	if err != nil {
		return nil
	}
	lowerBase := strings.ToLower(base)
	var suggestions []string
	for _, entry := range entries {
		name := strings.ToLower(entry.Name)
		if !strings.Contains(name, lowerBase) && !strings.Contains(lowerBase, name) {
			continue
		}
		suggestions = append(suggestions, entry.Name)
		if len(suggestions) == 3 {
			break
		}
	}
	return suggestions
}

// readFile classifies a regular file and returns a text page or a typed
// refusal.
func readFile(ctx context.Context, env *Env, file *os.File, info os.FileInfo, target *pathjail.Target, display string, in readInput) (*Result, error) {
	head := make([]byte, mediaHeadBytes)
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, readError(display, err)
	}
	head = head[:n]

	kind, refusal := detectKind(head, display)
	if refusal != nil {
		return nil, refusal
	}
	switch kind {
	case kindText:
	case kindImage, kindPDF:
		return readMedia(ctx, env, file, info, target, display, kind)
	default:
		return nil, &Error{
			Type:     "binary_file",
			Message:  fmt.Sprintf("%s is a binary file.", display),
			Metadata: pathMetadata(display),
		}
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, readError(display, err)
	}
	offset, limit := 1, maxReadLines
	if in.Offset != nil {
		offset = *in.Offset
	}
	if in.Limit != nil && *in.Limit < limit {
		limit = *in.Limit
	}
	page, err := readTextPage(ctx, file, offset, limit)
	if err != nil {
		var rangeErr *offsetError
		if errors.As(err, &rangeErr) {
			return nil, &Error{Type: "offset_out_of_range", Message: rangeErr.Error(), Metadata: pathMetadata(display)}
		}
		if errors.Is(err, errBinaryContent) {
			return nil, &Error{
				Type:     "binary_file",
				Message:  fmt.Sprintf("%s is a binary file.", display),
				Metadata: pathMetadata(display),
			}
		}
		return nil, readError(display, err)
	}
	if page.start == 1 && len(page.lines) > 0 {
		page.lines[0] = strings.TrimPrefix(page.lines[0], "\ufeff")
	}

	env.Tracker.Record(env.SessionID, target.Canonical, info)

	var text strings.Builder
	if len(page.lines) == 0 {
		fmt.Fprintf(&text, "Read file %s, 0 lines", display)
	} else {
		fmt.Fprintf(&text, "Read file %s, lines %d-%d\n", display, page.start, page.end)
		for i, line := range page.lines {
			fmt.Fprintf(&text, "%d: %s\n", page.start+i, line)
		}
	}
	if page.truncated {
		fmt.Fprintf(&text, "[Output truncated. Continue reading with offset: %d]", page.next)
	}

	metadata := map[string]any{
		"path":      display,
		"kind":      "text",
		"offset":    page.start,
		"lines":     len(page.lines),
		"bytes":     info.Size(),
		"truncated": page.truncated,
	}
	if page.truncated {
		metadata["nextOffset"] = page.next
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The read tool could not encode its metadata."}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text.String()}},
		Metadata: raw,
	}, nil
}

// readDirectory returns one page of a directory listing. Directories sort
// before files; a symlink is listed as a link and never followed.
func readDirectory(ctx context.Context, file *os.File, target *pathjail.Target, display string, in readInput) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := file.ReadDir(-1)
	if err != nil {
		return nil, readError(display, err)
	}
	type entry struct {
		name   string
		isDir  bool
		isLink bool
	}
	entries := make([]entry, 0, len(raw))
	for _, item := range raw {
		entries = append(entries, entry{
			name:   item.Name(),
			isDir:  item.IsDir(),
			isLink: item.Type()&os.ModeSymlink != 0,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].isDir != entries[j].isDir {
			return entries[i].isDir
		}
		return entries[i].name < entries[j].name
	})

	offset, limit := 1, maxReadLines
	if in.Offset != nil {
		offset = *in.Offset
	}
	if in.Limit != nil && *in.Limit < limit {
		limit = *in.Limit
	}
	total := len(entries)
	if total == 0 {
		if offset != 1 {
			return nil, &Error{
				Type:     "offset_out_of_range",
				Message:  fmt.Sprintf("Offset %d is out of range for this directory (0 entries)", offset),
				Metadata: pathMetadata(display),
			}
		}
		return directoryResult(display, 1, 0, nil, false, 1)
	}
	if offset > total {
		return nil, &Error{
			Type:     "offset_out_of_range",
			Message:  fmt.Sprintf("Offset %d is out of range for this directory (%d entries)", offset, total),
			Metadata: pathMetadata(display),
		}
	}

	var lines []string
	pageBytes := 0
	end := offset - 1
	for i := offset - 1; i < total; i++ {
		item := entries[i]
		line := item.name
		if item.isDir {
			line += "/"
		} else if item.isLink {
			line += "@"
		}
		if len(lines) >= limit {
			break
		}
		if len(lines) > 0 && pageBytes+len(line)+1 > maxReadBytes {
			break
		}
		lines = append(lines, line)
		pageBytes += len(line) + 1
		end = i + 1
	}
	truncated := end < total
	return directoryResult(display, offset, end, lines, truncated, end+1)
}

func directoryResult(display string, start, end int, lines []string, truncated bool, next int) (*Result, error) {
	var text strings.Builder
	if len(lines) == 0 {
		fmt.Fprintf(&text, "Read directory %s, 0 entries", display)
	} else {
		fmt.Fprintf(&text, "Read directory %s, entries %d-%d\n", display, start, end)
		for _, line := range lines {
			text.WriteString(line)
			text.WriteByte('\n')
		}
	}
	if truncated {
		fmt.Fprintf(&text, "[Output truncated. Continue reading with offset: %d]", next)
	}
	metadata := map[string]any{
		"path":      display,
		"kind":      "directory",
		"offset":    start,
		"entries":   len(lines),
		"truncated": truncated,
	}
	if truncated {
		metadata["nextOffset"] = next
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The read tool could not encode its metadata."}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text.String()}},
		Metadata: raw,
	}, nil
}

// File kinds detected from bytes.
const (
	kindText   = "text"
	kindImage  = "image"
	kindPDF    = "pdf"
	kindBinary = "binary"
)

// detectKind classifies a file from its first bytes and returns the kind and a
// typed refusal for encodings the text reader cannot handle.
func detectKind(head []byte, display string) (string, *Error) {
	switch {
	case bytes.HasPrefix(head, []byte{0x00, 0x00, 0xFE, 0xFF}), // UTF-32 BE
		bytes.HasPrefix(head, []byte{0xFF, 0xFE, 0x00, 0x00}), // UTF-32 LE
		bytes.HasPrefix(head, []byte{0xFE, 0xFF}),             // UTF-16 BE
		bytes.HasPrefix(head, []byte{0xFF, 0xFE}):             // UTF-16 LE
		return "", &Error{
			Type: "unsupported_encoding",
			Message: fmt.Sprintf("%s uses a UTF-16 or UTF-32 encoding. "+
				"Convert it to UTF-8 before reading it.", display),
			Metadata: pathMetadata(display),
		}
	}
	if info := media.Sniff(head); info.Kind != "" {
		return string(info.Kind), nil
	}
	if bytes.IndexByte(head, 0) >= 0 || !validUTF8Prefix(head) {
		return kindBinary, nil
	}
	return kindText, nil
}

// readMedia stores an image or PDF as an attachment and returns its file
// part. The bytes leave the filesystem once; the model sees a notice and the
// attachment identity, and the content is lowered at request build.
func readMedia(ctx context.Context, env *Env, file *os.File, info os.FileInfo, target *pathjail.Target, display, kind string) (*Result, error) {
	if env.Attachments == nil {
		return nil, &Error{
			Type:     "internal_error",
			Message:  "The read tool has no attachment store.",
			Metadata: pathMetadata(display),
		}
	}
	if info.Size() > media.MaxUploadBytes {
		return nil, &Error{
			Type:     "media_too_large",
			Message:  fmt.Sprintf("%s is larger than the 20 MiB media limit.", display),
			Metadata: pathMetadata(display),
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, readError(display, err)
	}
	attachment, err := env.Attachments.StoreAttachment(ctx, AttachmentInput{
		SessionID: env.SessionID,
		Filename:  filepath.Base(display),
		Reader:    file,
		RefType:   AttachmentRefToolCall,
		RefID:     env.CallID,
	})
	if err != nil {
		// The runner logs the cause and reports internal_error to the model.
		return nil, fmt.Errorf("tool: store media attachment: %w", err)
	}

	env.Tracker.Record(env.SessionID, target.Canonical, info)

	notice := "Image read successfully: " + display
	if kind == kindPDF {
		notice = "PDF read successfully: " + display
	}
	metadata := map[string]any{
		"path":         display,
		"kind":         kind,
		"mime":         attachment.MIME,
		"size":         attachment.Size,
		"sha256":       attachment.SHA256,
		"attachmentID": attachment.ID,
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The read tool could not encode its metadata."}
	}
	return &Result{
		Content: []protocol.ToolContentPart{
			{Type: "text", Text: notice},
			{Type: "file", AttachmentID: attachment.ID, MIME: attachment.MIME, Name: attachment.Filename},
		},
		Metadata: raw,
	}, nil
}

// validUTF8Prefix reports whether b is valid UTF-8, allowing a single
// incomplete rune at the end because the head is a fixed-size read.
func validUTF8Prefix(b []byte) bool {
	if utf8.Valid(b) {
		return true
	}
	start := len(b) - utf8.UTFMax
	if start < 0 {
		start = 0
	}
	for i := len(b) - 1; i >= start; i-- {
		if !utf8.RuneStart(b[i]) {
			continue
		}
		if !utf8.FullRune(b[i:]) {
			return utf8.Valid(b[:i])
		}
		break
	}
	return false
}

// textPage is one paged window of a text file.
type textPage struct {
	start     int
	end       int
	lines     []string
	truncated bool
	next      int
}

// offsetError reports an offset past the end of the file or directory.
type offsetError struct {
	offset   int
	total    int
	kind     string
	totalLbl string
}

func (e *offsetError) Error() string {
	return fmt.Sprintf("Offset %d is out of range for this %s (%d %s)",
		e.offset, e.kind, e.total, e.totalLbl)
}

// readTextPage returns the requested window and stops after the page plus one
// line, which is all it needs to know that more content follows. A page that
// starts past EOF scans only until EOF, because the error reports the total.
func readTextPage(ctx context.Context, r io.Reader, offset, limit int) (textPage, error) {
	scanner := newLineScanner(r)
	var page textPage
	page.start = offset
	total := 0
	pageBytes := 0
	for {
		if total%256 == 0 {
			if err := ctx.Err(); err != nil {
				return textPage{}, err
			}
		}
		line, longer, ok, err := scanner.next()
		if err != nil {
			return textPage{}, err
		}
		if !ok {
			break
		}
		total++
		if total < offset {
			continue
		}
		clamped := clampLine(line, longer)
		size := len(clamped) + 12 // "N: " prefix and newline, generously
		if len(page.lines) >= limit || (len(page.lines) > 0 && pageBytes+size > maxReadBytes) {
			// This line exists but does not fit: more content follows.
			page.truncated = true
			page.next = page.end + 1
			break
		}
		page.lines = append(page.lines, clamped)
		pageBytes += size
		page.end = total
	}
	if total == 0 {
		if offset == 1 {
			return textPage{start: 1, end: 0}, nil
		}
		return textPage{}, &offsetError{offset: offset, total: 0, kind: "file", totalLbl: "lines"}
	}
	if offset > total {
		return textPage{}, &offsetError{offset: offset, total: total, kind: "file", totalLbl: "lines"}
	}
	return page, nil
}

// clampLine limits a line to 2000 runes, appending the documented marker.
func clampLine(line string, longer bool) string {
	if !longer && utf8.RuneCountInString(line) <= maxReadLineRunes {
		return line
	}
	index := 0
	for n := 0; n < maxReadLineRunes; n++ {
		if index >= len(line) {
			return line
		}
		_, size := utf8.DecodeRuneInString(line[index:])
		index += size
	}
	return line[:index] + "... (line truncated to 2000 chars)"
}

// pathMetadata is the failure metadata every read refusal carries.
func pathMetadata(display string) json.RawMessage {
	raw, err := json.Marshal(map[string]string{"path": display})
	if err != nil {
		return nil
	}
	return raw
}

// externalBoundary is the external-directory rule resource for a target.
func externalBoundary(target *pathjail.Target) string {
	dir := target.Canonical
	if !target.Exists || !target.IsDir {
		dir = filepath.Dir(target.Canonical)
	}
	return filepath.ToSlash(dir) + "/*"
}

// openError maps an open failure to a typed tool failure.
func openError(display string, err error) *Error {
	switch {
	case errors.Is(err, pathjail.ErrEscapesRoot):
		return &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("%s cannot be accessed through the workspace root.", display),
			Metadata: pathMetadata(display),
		}
	case errors.Is(err, os.ErrPermission):
		return &Error{
			Type:     "access_denied",
			Message:  fmt.Sprintf("Permission denied: %s", display),
			Metadata: pathMetadata(display),
		}
	default:
		return &Error{
			Type:     "read_failed",
			Message:  fmt.Sprintf("Could not read %s.", display),
			Metadata: pathMetadata(display),
		}
	}
}

// readError maps a read failure to a typed tool failure.
func readError(display string, err error) *Error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return &Error{Type: "aborted", Message: "The tool call was cancelled."}
	default:
		return &Error{
			Type:     "read_failed",
			Message:  fmt.Sprintf("Could not read %s.", display),
			Metadata: pathMetadata(display),
		}
	}
}

// lineScanner reads one line at a time with bounded memory. It validates
// UTF-8 and NUL bytes over the whole line, not only the captured prefix.
type lineScanner struct {
	reader  *bufio.Reader
	capture []byte
	carry   []byte
	// overflow reports that the current line was longer than the capture.
	overflow bool
}

func newLineScanner(r io.Reader) *lineScanner {
	return &lineScanner{reader: bufio.NewReaderSize(r, 64*1024)}
}

// next returns the next line, whether it was longer than the capture, and
// whether a line was read at all.
func (s *lineScanner) next() (string, bool, bool, error) {
	s.capture = s.capture[:0]
	s.carry = s.carry[:0]
	s.overflow = false
	sawAny := false
	var lastByte byte

	for {
		chunk, err := s.reader.ReadSlice('\n')
		if len(chunk) > 0 {
			sawAny = true
			data := chunk
			if err == nil {
				data = chunk[:len(chunk)-1]
				if len(data) > 0 {
					lastByte = data[len(data)-1]
				}
			} else {
				lastByte = chunk[len(chunk)-1]
			}
			if err := s.consume(data); err != nil {
				return "", false, false, err
			}
		}
		switch {
		case err == nil:
			// End of line.
			if len(s.carry) > 0 {
				return "", false, false, errBinaryContent
			}
			text := string(s.capture)
			if lastByte == '\r' {
				text = strings.TrimSuffix(text, "\r")
			}
			return text, s.overflow, true, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if !sawAny {
				return "", false, false, nil
			}
			if len(s.carry) > 0 {
				return "", false, false, errBinaryContent
			}
			text := string(s.capture)
			if lastByte == '\r' {
				text = strings.TrimSuffix(text, "\r")
			}
			return text, s.overflow, true, nil
		default:
			return "", false, false, err
		}
	}
}

// consume validates one chunk and appends it to the bounded capture.
func (s *lineScanner) consume(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return errBinaryContent
	}

	validate := data
	if len(s.carry) > 0 {
		combined := make([]byte, 0, len(s.carry)+len(data))
		combined = append(combined, s.carry...)
		combined = append(combined, data...)
		validate = combined
		s.carry = s.carry[:0]
	}
	index := 0
	for index < len(validate) {
		r, size := utf8.DecodeRune(validate[index:])
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRune(validate[index:]) {
				break
			}
			return errBinaryContent
		}
		index += size
	}
	if index < len(validate) {
		s.carry = append(s.carry[:0], validate[index:]...)
	}

	if len(s.capture) < maxLineCapture {
		remaining := maxLineCapture - len(s.capture)
		take := data
		if len(take) > remaining {
			take = take[:remaining]
			s.overflow = true
		}
		s.capture = append(s.capture, take...)
	} else {
		s.overflow = true
	}
	return nil
}
