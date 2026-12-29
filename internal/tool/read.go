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

	"github.com/ijkzen/artemis/internal/instruction"
	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/shelltext"
	"github.com/ijkzen/artemis/protocol"
)

// Read limits from the core-tool contract.
const (
	maxReadLines     = 2000
	maxReadBytes     = 50 * 1024
	maxReadLineRunes = 2000
	// maxLineCaptureRunes keeps one extra rune beyond the clamp limit so a
	// trailing CR on a 2,000-rune line can be stripped before deciding to clamp.
	// 2,001 four-byte runes need at most 8,004 bytes regardless of line length.
	maxLineCaptureRunes = maxReadLineRunes + 1
	maxPathLen          = 4 * 1024
	mediaHeadBytes      = 8 * 1024
)

// errBinaryContent marks content containing a NUL byte, which read treats as binary.
var errBinaryContent = errors.New("tool: content contains a NUL byte")

// Read is the read tool: line-numbered paged text (lossily decoding non-UTF-8
// bytes as U+FFFD), directory listings, and typed refusals for NUL/binary files.
type Read struct{}

// Name implements Tool.
func (*Read) Name() string { return "read" }

// ReadOnly implements ReadOnlyTool: read has no external mutation side effect,
// so its committed tool.success result is safe for P1-3 committed-result stream
// recovery (never triggers blind re-execution of the read call).
func (*Read) ReadOnly() bool { return true }

// Description implements Tool.
func (*Read) Description() string {
	return "Read a file or directory. Text files are returned with a line-number " +
		"prefix; never include that prefix in oldString or newString. Non-UTF-8 text " +
		"bytes are lossily replaced with U+FFFD; NUL-containing or binary files are " +
		"refused. Images and PDFs are returned as attachments. offset is a 1-based " +
		"line or directory entry; limit defaults to 2000."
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

// loadReadInstructions discovers AGENTS.md files between a successful read's
// directory and the session root (exclusive) and hands them to the session's
// InstructionLoader. External reads and loader failures never fail the read.
// isDir is the opened handle's actual kind, not the pre-approval guess.
func loadReadInstructions(ctx context.Context, env *Env, target *pathjail.Target, isDir bool) {
	if env.InstructionLoader == nil || target.External || env.Jail == nil {
		return
	}
	paths := instruction.DiscoverNearby(env.Jail.SessionDir(), target.Canonical, isDir)
	if len(paths) == 0 {
		return
	}
	_ = env.InstructionLoader.LoadInstructions(ctx, env.SessionID, paths)
}

// readTarget opens one resolved target and reads it.
func readTarget(ctx context.Context, env *Env, target *pathjail.Target, display string, in readInput) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Share PathLocks with edit/write/patch so a concurrent mutation cannot
	// tear this read between open/stat and page read (P1-4).
	unlock := env.Locks.RLock(target.Canonical)
	defer unlock()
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

	// The type check and the open happen through two Root handles; a file
	// swapped for a different file in between is reported as an ordinary read
	// failure rather than a separate identity contract.
	if !os.SameFile(info, opened) {
		return nil, readError(display, errors.New("file changed while opening"))
	}

	if opened.IsDir() {
		result, err := readDirectory(ctx, env, file, target, display, in)
		if err == nil {
			loadReadInstructions(ctx, env, target, true)
		}
		return result, err
	}
	if !opened.Mode().IsRegular() {
		return nil, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}
	result, err := readFile(ctx, env, file, opened, target, display, in)
	if err == nil {
		loadReadInstructions(ctx, env, target, false)
	}
	return result, err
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

	kind := detectKind(head)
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
	maxLines, maxBytes := outputCaps(env)
	offset, limit := 1, maxLines
	if in.Offset != nil {
		offset = *in.Offset
	}
	if in.Limit != nil && *in.Limit < limit {
		limit = *in.Limit
	}
	page, err := readTextPage(ctx, file, offset, limit, maxBytes)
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
func readDirectory(ctx context.Context, env *Env, file *os.File, target *pathjail.Target, display string, in readInput) (*Result, error) {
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

	maxLines, maxBytes := outputCaps(env)
	offset, limit := 1, maxLines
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
		if len(lines) > 0 && pageBytes+len(line)+1 > maxBytes {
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

// detectKind classifies a file from its first bytes. Media magic wins; any NUL
// byte in the head (which includes typical UTF-16/UTF-32 text) marks binary.
// Invalid UTF-8 alone is text and is decoded lossily downstream. No BOM-based
// UTF-16/UTF-32 refusal and no transcoding.
func detectKind(head []byte) string {
	if info := media.Sniff(head); info.Kind != "" {
		return string(info.Kind)
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return kindBinary
	}
	return kindText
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
func readTextPage(ctx context.Context, r io.Reader, offset, limit, maxBytes int) (textPage, error) {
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
		clamped := shelltext.ClampLine(line, longer)
		size := len(clamped) + 12 // "N: " prefix and newline, generously
		if len(page.lines) >= limit || (len(page.lines) > 0 && pageBytes+size > maxBytes) {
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

// lineScanner reads one line at a time with bounded memory and lossily decodes
// UTF-8. It checks NUL over the whole line (not only the captured prefix) and
// captures whole decoded runes up to maxLineCaptureRunes, so long invalid lines
// never grow memory without bound and never split a multi-byte U+FFFD or rune.
type lineScanner struct {
	reader   *bufio.Reader
	decoder  lossyDecoder
	capture  []byte
	runes    int
	overflow bool
}

func newLineScanner(r io.Reader) *lineScanner {
	return &lineScanner{reader: bufio.NewReaderSize(r, 64*1024)}
}

// next returns the next decoded line (CR stripped when the line is fully
// captured), whether it exceeded the capture rune budget, and whether a line
// was read at all.
func (s *lineScanner) next() (string, bool, bool, error) {
	s.capture = s.capture[:0]
	s.decoder.reset()
	s.runes = 0
	s.overflow = false
	sawAny := false

	for {
		chunk, err := s.reader.ReadSlice('\n')
		if len(chunk) > 0 {
			sawAny = true
			data := chunk
			if err == nil {
				data = chunk[:len(chunk)-1]
			}
			if consumeErr := s.consume(data); consumeErr != nil {
				return "", false, false, consumeErr
			}
		}
		switch {
		case err == nil:
			text, longer := s.finishLine()
			return text, longer, true, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if !sawAny {
				return "", false, false, nil
			}
			text, longer := s.finishLine()
			return text, longer, true, nil
		default:
			return "", false, false, err
		}
	}
}

func (s *lineScanner) finishLine() (string, bool) {
	if !s.overflow {
		var scratch [16]byte
		s.appendRunes(s.decoder.flush(scratch[:0]))
		s.capture = bytes.TrimSuffix(s.capture, []byte{'\r'})
	}
	return string(s.capture), s.overflow
}

// consume checks one chunk for NUL and decodes its runes into the bounded
// capture. Once the line exceeds the capture budget only NUL is still checked.
func (s *lineScanner) consume(data []byte) error {
	if bytes.IndexByte(data, 0) >= 0 {
		return errBinaryContent
	}
	for _, b := range data {
		if s.overflow {
			break
		}
		var scratch [16]byte
		s.appendRunes(s.decoder.push(b, scratch[:0]))
	}
	return nil
}

func (s *lineScanner) appendRunes(encoded []byte) {
	for len(encoded) > 0 && !s.overflow {
		r, size := utf8.DecodeRune(encoded)
		encoded = encoded[size:]
		s.runes++
		if s.runes > maxLineCaptureRunes {
			s.overflow = true
			return
		}
		s.capture = utf8.AppendRune(s.capture, r)
	}
}
