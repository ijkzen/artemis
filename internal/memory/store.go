package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// IndexChange records one added, updated, or removed MEMORY.md line.
type IndexChange struct {
	Kind    string // "added" | "updated" | "removed"
	File    string
	OldLine string
	NewLine string
}

// Problem describes an external file's invalid YAML or body layout.
type Problem struct {
	File   string
	Kind   string // "yaml" | "layout"
	Reason string
}

// Relocation describes free-form MEMORY.md lines moved into a new fact file.
type Relocation struct {
	File      string // root-relative path
	FilePath  string // absolute path
	LineCount int
}

// ReconcileResult is one reconciliation pass outcome.
type ReconcileResult struct {
	Content         string
	Changes         []IndexChange
	Wrote           bool
	Unreadable      bool
	Relocated       *Relocation
	ChangedProblems []Problem
}

type scannedFact struct {
	file           string
	signature      string
	hash           string
	title          string
	description    string
	hasDescription bool
	yamlError      string
	layoutProblem  string
}

type rootScanState struct {
	initialized     bool
	files           map[string]scannedFact
	pendingProblems map[string]Problem
}

type renderedIndexCache struct {
	signature string
	formatted string
}

// Store owns per-root mutexes, scan caches, and rendered-index caches shared by
// foreground tools, Bash post-run hooks, and background extraction. Methods are
// safe for concurrent use by multiple goroutines.
type Store struct {
	mu          sync.Mutex
	rootLocks   map[string]*sync.Mutex
	scans       map[string]*rootScanState
	renderCache map[string]renderedIndexCache
}

// NewStore returns an empty shared memory store cache.
func NewStore() *Store {
	return &Store{
		rootLocks:   make(map[string]*sync.Mutex),
		scans:       make(map[string]*rootScanState),
		renderCache: make(map[string]renderedIndexCache),
	}
}

var defaultStore = NewStore()

// DefaultStore returns the process-wide fallback store used when tool.Env does
// not carry an explicit MemoryStore.
func DefaultStore() *Store { return defaultStore }

func (s *Store) rootMutex(root string) *sync.Mutex {
	r := cleanAbs(root)
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.rootLocks[r]
	if !ok {
		m = &sync.Mutex{}
		s.rootLocks[r] = m
	}
	return m
}

// WithRootLock runs fn while holding root's reconcile mutex. Nested calls for the
// same root would deadlock (non-reentrant by design, matching strict lock order).
func (s *Store) WithRootLock(root string, fn func() error) error {
	m := s.rootMutex(root)
	m.Lock()
	defer m.Unlock()
	return fn()
}

// Reconcile reconciles one root's MEMORY.md from its fact files under root lock.
func (s *Store) Reconcile(ctx context.Context, root string) (ReconcileResult, error) {
	var res ReconcileResult
	err := s.WithRootLock(root, func() error {
		var err error
		res, err = s.reconcileLocked(ctx, root, "")
		return err
	})
	return res, err
}

type memoryReadResult struct {
	content     string
	lineEndings string
}

func readRootFile(root, rel string, maxBytes int64) (memoryReadResult, bool, error) {
	rfs, err := os.OpenRoot(cleanAbs(root))
	if err != nil {
		return memoryReadResult{}, false, err
	}
	defer func() { _ = rfs.Close() }()
	f, err := rfs.Open(filepath.FromSlash(rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return memoryReadResult{}, false, os.ErrNotExist
		}
		return memoryReadResult{}, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return memoryReadResult{}, false, fmt.Errorf("memory: target %s is not a regular file", rel)
	}
	limited := io.Reader(f)
	if maxBytes > 0 {
		limited = io.LimitReader(f, maxBytes+1)
	}
	b, err := io.ReadAll(limited)
	if err != nil {
		return memoryReadResult{}, false, err
	}
	if maxBytes > 0 && int64(len(b)) > maxBytes {
		b = b[:maxBytes]
	}
	content := string(b)
	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	return memoryReadResult{content: content, lineEndings: eol}, true, nil
}

var errTargetExists = errors.New("memory: file exists")

// writeRootFileDirect performs ADR-0020 direct in-place write through os.Root
// with handle fstat, Truncate(0), and full write. New files get mode 0600;
// existing files keep their current mode. createOnly uses O_EXCL.
func writeRootFileDirect(root, rel string, data []byte, createOnly bool) error {
	_ = EnsureRoot(root)
	rfs, err := os.OpenRoot(cleanAbs(root))
	if err != nil {
		return err
	}
	defer func() { _ = rfs.Close() }()
	native := filepath.FromSlash(rel)
	dir := filepath.Dir(native)
	if dir != "." {
		if err := rfs.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	existed := true
	if _, err := rfs.Stat(native); errors.Is(err, os.ErrNotExist) {
		existed = false
	}
	flags := os.O_WRONLY | os.O_CREATE
	if createOnly {
		flags |= os.O_EXCL
	}
	f, err := rfs.OpenFile(native, flags, 0o600)
	if err != nil {
		if createOnly && errors.Is(err, os.ErrExist) {
			return errTargetExists
		}
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("memory: %s is not a regular file", rel)
	}
	if !existed || createOnly {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	written := 0
	for written < len(data) {
		n, werr := f.Write(data[written:])
		written += n
		if werr != nil {
			return werr
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return f.Close()
}

func scanSignature(info os.FileInfo) string {
	if info == nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func problemsOf(e scannedFact) []Problem {
	if e.yamlError != "" {
		return []Problem{{File: e.file, Kind: "yaml", Reason: e.yamlError}}
	}
	if e.layoutProblem != "" {
		return []Problem{{File: e.file, Kind: "layout", Reason: e.layoutProblem}}
	}
	return nil
}

func (s *Store) scanFacts(root string) []scannedFact {
	r := cleanAbs(root)
	paths := collectMemoryPaths(r)
	s.mu.Lock()
	sc := s.scans[r]
	if sc == nil {
		sc = &rootScanState{files: make(map[string]scannedFact), pendingProblems: make(map[string]Problem)}
		s.scans[r] = sc
	}
	prevFiles := make(map[string]scannedFact, len(sc.files))
	for k, v := range sc.files {
		prevFiles[k] = v
	}
	initialized := sc.initialized
	s.mu.Unlock()

	type item struct {
		entry     scannedFact
		isChanged bool
	}
	items := make([]item, len(paths))
	for i, p := range paths {
		rel := RelativeSlashPath(r, p)
		if rel == "" {
			rel = filepath.Base(p)
		}
		var prev scannedFact
		var hadPrev bool
		if initialized {
			prev, hadPrev = prevFiles[rel]
		}
		sig := statSignatureOf(p)
		if hadPrev && sig != "" && prev.signature == sig {
			items[i] = item{entry: prev, isChanged: false}
			continue
		}
		entry := readScannedFact(r, rel, sig)
		isChanged := initialized && (!hadPrev || (sig != "" && prev.signature != "" && prev.hash != entry.hash))
		items[i] = item{entry: entry, isChanged: isChanged}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sc.initialized = true
	sc.files = make(map[string]scannedFact, len(items))
	out := make([]scannedFact, 0, len(items))
	for _, it := range items {
		sc.files[it.entry.file] = it.entry
		out = append(out, it.entry)
		if !it.isChanged {
			continue
		}
		probs := problemsOf(it.entry)
		if len(probs) == 0 {
			delete(sc.pendingProblems, it.entry.file)
		} else {
			sc.pendingProblems[it.entry.file] = probs[len(probs)-1]
		}
	}
	return out
}

func (s *Store) drainPendingProblems(root string) []Problem {
	r := cleanAbs(root)
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.scans[r]
	if sc == nil || len(sc.pendingProblems) == 0 {
		return nil
	}
	var files []string
	for f := range sc.pendingProblems {
		files = append(files, f)
	}
	sort.Strings(files)
	out := make([]Problem, 0, len(files))
	for _, f := range files {
		if e, ok := sc.files[f]; ok {
			if probs := problemsOf(e); len(probs) > 0 {
				out = append(out, probs...)
			}
		}
		delete(sc.pendingProblems, f)
	}
	return out
}

func statSignatureOf(absPath string) string {
	st, err := os.Stat(absPath)
	if err != nil {
		return ""
	}
	return scanSignature(st)
}

const maxScanFileBytes = 256 * 1024

func readScannedFact(root, rel, sig string) scannedFact {
	e := scannedFact{file: rel, signature: sig, title: stemOf(rel)}
	rfs, err := os.OpenRoot(root)
	if err != nil {
		return e
	}
	defer func() { _ = rfs.Close() }()
	f, err := rfs.Open(filepath.FromSlash(rel))
	if err != nil {
		return e
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxScanFileBytes+1))
	if err != nil {
		return e
	}
	truncated := int64(len(b)) > maxScanFileBytes
	if truncated {
		b = b[:maxScanFileBytes]
	}
	content := string(b)
	e.hash = shaHex(content)
	fm := parseFrontmatter(content)
	e.description = fm.Description
	e.hasDescription = fm.HasDescription
	if fm.Name != "" {
		e.title = fm.Name
	}
	if fm.YAMLProblem != "" {
		e.yamlError = fm.YAMLProblem
	} else if !truncated {
		// ZCode checks layout on normalizeBody(raw), not raw unwrapped body.
		e.layoutProblem = checkBodyOnScan(content)
	}
	return e
}

func keepExistingEntries(raw string, invalidSet map[string]bool) map[string]indexEntry {
	out := make(map[string]indexEntry)
	if len(invalidSet) == 0 || raw == "" {
		return out
	}
	for _, line := range strings.Split(raw, "\n") {
		entry, ok := parseIndexEntry(line)
		if ok && invalidSet[entry.File] {
			if _, exists := out[entry.File]; !exists {
				out[entry.File] = entry
			}
		}
	}
	return out
}

const notesDescription = "Notes carried over from MEMORY.md, which is now generated from the memory files; not yet sorted into separate memories"

func (s *Store) relocateIndexNotes(root string, notes []string, sessionID string) *Relocation {
	hash := shaHex(strings.Join(notes, "\n"))[:8]
	now := time.Now()
	for i := 1; i <= 5; i++ {
		stem := "index-notes-" + hash
		if i > 1 {
			stem = fmt.Sprintf("%s-%d", stem, i)
		}
		rel := stem + ".md"
		candidate := buildRelocatedNoteContent(stem, notes, now, sessionID)
		existing, exists, rerr := readRootFile(root, rel, 0)
		if rerr == nil && exists {
			if BodyOf(existing.content) == BodyOf(candidate) {
				return &Relocation{File: rel, FilePath: filepath.Join(cleanAbs(root), filepath.FromSlash(rel)), LineCount: len(notes)}
			}
			continue
		}
		werr := writeRootFileDirect(root, rel, []byte(candidate), true)
		if werr == nil {
			return &Relocation{File: rel, FilePath: filepath.Join(cleanAbs(root), filepath.FromSlash(rel)), LineCount: len(notes)}
		}
		if errors.Is(werr, errTargetExists) {
			continue
		}
		return nil
	}
	return nil
}

func buildRelocatedNoteContent(stem string, notes []string, now time.Time, sessionID string) string {
	lines := []string{
		"---",
		"name: " + stem,
		"description: " + notesDescription,
		"metadata:",
		"  node_type: memory",
		"  type: reference",
		"  created: " + formatLocalDate(now),
		"  updated: " + formatLocalDate(now),
		"---",
		currentMarker,
	}
	lines = append(lines, notes...)
	lines = append(lines, "", historyMarker, "")
	content := strings.Join(lines, "\n")
	if sessionID != "" {
		content, _ = stampMetadata(content, nil, sessionID, now)
	}
	return content
}

func (s *Store) reconcileLocked(ctx context.Context, root string, sessionID string) (ReconcileResult, error) {
	_ = EnsureRoot(root)
	readRes, exists, rerr := readRootFile(root, IndexFileName, 0)
	raw := ""
	if rerr == nil && exists {
		raw = readRes.content
	} else if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return ReconcileResult{Unreadable: true}, nil
	}

	files := s.scanFacts(root)
	invalidSet := make(map[string]bool)
	for _, f := range files {
		if f.yamlError != "" || !f.hasDescription {
			invalidSet[f.file] = true
		}
	}
	keep := keepExistingEntries(raw, invalidSet)
	var items []indexItem
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return ReconcileResult{}, err
		}
		old, hasOld := keep[f.file]
		switch {
		case f.yamlError != "":
			if hasOld {
				items = append(items, indexItem{file: f.file, title: old.Title, desc: old.Hook})
			} else {
				items = append(items, indexItem{file: f.file, title: f.title, desc: ""})
			}
		case f.hasDescription:
			items = append(items, indexItem{file: f.file, title: f.title, desc: f.description})
		default:
			if hasOld {
				items = append(items, indexItem{file: f.file, title: old.Title, desc: old.Hook})
			}
		}
	}

	proj := applyIndexProjection(raw, items, projOptions{removeMissing: true, relocateNotes: true})
	outContent := proj.content
	var relocated *Relocation
	changes := append([]IndexChange(nil), proj.changes...)

	if len(proj.notes) > 0 {
		if rel := s.relocateIndexNotes(root, proj.notes, sessionID); rel != nil {
			relocated = rel
			extra := indexItem{file: rel.File, title: stemOf(rel.File), desc: notesDescription}
			nextItems := append(append([]indexItem(nil), items...), extra)
			second := applyIndexProjection(proj.content, nextItems, projOptions{})
			outContent = second.content
			changes = append(changes, second.changes...)
		} else {
			fallback := applyIndexProjection(raw, items, projOptions{removeMissing: true, relocateNotes: false})
			outContent = fallback.content
			changes = fallback.changes
		}
	}

	res := ReconcileResult{Content: outContent, Changes: changes, Relocated: relocated}
	if outContent != raw {
		toWrite := outContent
		if readRes.lineEndings == "\r\n" && !strings.Contains(toWrite, "\r") {
			toWrite = strings.ReplaceAll(toWrite, "\n", "\r\n")
		}
		if werr := writeRootFileDirect(root, IndexFileName, []byte(toWrite), false); werr != nil {
			return res, werr
		}
		res.Wrote = true
	}
	res.ChangedProblems = s.drainPendingProblems(root)
	return res, nil
}

// AfterWriteLocked formats the ZCode VAt memoryNote for a fact file just written.
// The caller must hold the root lock (e.g. inside WithRootLock).
func (s *Store) AfterWriteLocked(ctx context.Context, root, filePath, oldContent string, oldExists bool, newContent string, sessionID string) string {
	rel := RelativeSlashPath(root, filePath)
	nfm := parseFrontmatter(newContent)
	if !nfm.HasDescription {
		return "[memory] saved " + rel + " — no description in its frontmatter, so it has no index line. Add one: a one-line summary of this memory, written from its latest content only."
	}
	res, err := s.reconcileLocked(ctx, root, sessionID)
	if err != nil {
		return "[memory] saved " + rel + " — MEMORY.md could not be updated right now; it is regenerated from the memory files on the next memory write or file-changing command."
	}
	othersChanged := 0
	var mineKind string
	for _, ch := range res.Changes {
		if res.Relocated != nil && ch.File == res.Relocated.File {
			continue
		}
		if ch.File == rel {
			mineKind = ch.Kind
		} else {
			othersChanged++
		}
	}
	var extra strings.Builder
	if othersChanged > 0 {
		plural := "s"
		if othersChanged == 1 {
			plural = ""
		}
		fmt.Fprintf(&extra, " %d other index line%s reconciled.", othersChanged, plural)
	}
	if res.Relocated != nil {
		extra.WriteString("\n[memory] " + formatRelocationSentence(*res.Relocated))
	}
	probs := make([]string, 0)
	for _, p := range res.ChangedProblems {
		if p.File == rel {
			continue
		}
		probs = append(probs, formatProblemLine(p))
	}
	extra.WriteString(formatProblemLinesCapped(probs))

	base := "[memory] saved " + rel
	switch mineKind {
	case "added":
		return base + " — index line added from description." + extra.String()
	case "updated":
		return base + " — index line updated from description." + extra.String()
	default:
		oldCur := currentRuleText(oldContent)
		newCur := currentRuleText(newContent)
		bodyChanged := oldExists && oldCur != newCur
		oldDesc := ""
		if oldExists {
			ofm := parseFrontmatter(oldContent)
			if ofm.HasDescription {
				oldDesc = collapseAllWhitespace(ofm.Description)
			}
		}
		descUnchanged := oldDesc != "" && oldDesc == collapseAllWhitespace(nfm.Description)
		if bodyChanged && descUnchanged {
			return base + " — body changed but description did not. If the memory changed, rewrite description from its latest content: the index line is generated from it." + extra.String()
		}
		return base + " — index line unchanged." + extra.String()
	}
}

func currentRuleText(content string) string {
	body := BodyOf(content)
	if c, _, ok := splitBodySections(body); ok {
		return collapseAllWhitespace(c)
	}
	return collapseAllWhitespace(body)
}

func formatRelocationSentence(r Relocation) string {
	plural := "s"
	verb := "were"
	if r.LineCount == 1 {
		plural = ""
		verb = "was"
	}
	return fmt.Sprintf("%d line%s in MEMORY.md %s not an index entry. MEMORY.md only holds generated lines, so %s moved, unchanged, into the memory file %s.",
		r.LineCount, plural, verb, pluralOrIt(r.LineCount), r.File)
}

func pluralOrIt(n int) string {
	if n == 1 {
		return "it"
	}
	return "they"
}

func formatProblemLine(p Problem) string {
	if p.Kind == "yaml" {
		return "[memory] " + p.File + ": frontmatter is not valid YAML (" + firstLineOf(p.Reason) + "); its index line is not updated until you fix the file. " + yamlQuoteHint
	}
	return "[memory] " + p.File + " was changed outside Write/Edit and does not follow the memory file layout: " + p.Reason + ". " + bodyLayoutSummary + " Rewrite it with Write or Edit."
}

const (
	yamlQuoteHint     = `Quote any value that contains ": " or starts with a quote or backtick, e.g. description: "…".`
	bodyLayoutSummary = "The body of a memory file is `[Current Memory]` + the current rule, then `[Memory History]` + zero or more `- [retired] old rule` lines."
)

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func formatProblemLinesCapped(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	formatted := make([]string, 0, min(len(lines), 20))
	for _, l := range lines {
		formatted = append(formatted, "- "+l)
	}
	if len(lines) <= 20 {
		return "\n" + strings.Join(formatted, "\n")
	}
	out := formatted[:20]
	out = append(out, fmt.Sprintf("- … and %d more memory files have the same problem", len(lines)-20))
	return "\n" + strings.Join(out, "\n")
}

func formatProblemBlock(res ReconcileResult) string {
	var parts []string
	if res.Relocated != nil {
		parts = append(parts, "[memory] "+formatRelocationSentence(*res.Relocated))
	}
	lines := make([]string, 0, len(res.ChangedProblems))
	for _, p := range res.ChangedProblems {
		lines = append(lines, formatProblemLine(p))
	}
	if block := formatProblemLinesCapped(lines); block != "" {
		parts = append(parts, strings.TrimPrefix(block, "\n"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n")
}

// FormatShellNote formats reconcile changes/problems after Bash runs (ZCode JWo).
func FormatShellNote(res ReconcileResult) string {
	var parts []string
	var filtered []IndexChange
	for _, c := range res.Changes {
		if res.Relocated != nil && c.File == res.Relocated.File {
			continue
		}
		filtered = append(filtered, c)
	}
	if len(filtered) > 0 {
		shown := make([]string, 0, min(len(filtered), 20))
		for _, c := range filtered {
			shown = append(shown, c.Kind+" "+c.File)
			if len(shown) == 20 {
				break
			}
		}
		extra := ""
		if len(filtered) > 20 {
			extra = fmt.Sprintf(", and %d more", len(filtered)-20)
		}
		parts = append(parts, fmt.Sprintf("[memory] index reconciled from file frontmatter: %s%s.", strings.Join(shown, ", "), extra))
	}
	if res.Unreadable {
		parts = append(parts, "[memory] MEMORY.md could not be read as text, so the index was not updated.")
	}
	if block := formatProblemBlock(ReconcileResult{Relocated: res.Relocated, ChangedProblems: res.ChangedProblems}); block != "" {
		parts = append(parts, block)
	}
	return strings.Join(parts, "\n")
}

// RenderIndexReminder renders non-empty formatted indexes for roots in user, host,
// project order inside one <untrusted-<nonce>> wrapper; "" when all are empty.
func (s *Store) RenderIndexReminder(roots ScopeRoots, nonce string) string {
	var blocks []string
	for _, r := range roots.List() {
		formatted := s.formattedIndexCached(r)
		if formatted == "" {
			continue
		}
		blocks = append(blocks, "Contents of "+filepath.ToSlash(filepath.Join(r, IndexFileName))+" ("+ScopeLabel(r, roots)+"):\n\n"+formatted)
	}
	if len(blocks) == 0 {
		return ""
	}
	tag := "untrusted-" + nonce
	return "<" + tag + ">\n" + strings.Join(blocks, "\n\n") + "\n</" + tag + ">"
}

func (s *Store) formattedIndexCached(root string) string {
	rel := IndexFileName
	full := filepath.Join(root, rel)
	sig := statSignatureOf(full)
	s.mu.Lock()
	cached, ok := s.renderCache[root]
	s.mu.Unlock()
	if ok && cached.signature == sig && sig != "" {
		return cached.formatted
	}
	readRes, exists, err := readRootFile(root, rel, maxScanFileBytes)
	formatted := ""
	if err == nil && exists {
		formatted = FormatIndexForPrompt(readRes.content)
	}
	s.mu.Lock()
	s.renderCache[root] = renderedIndexCache{signature: sig, formatted: formatted}
	s.mu.Unlock()
	return formatted
}

func checkBodyOnScan(content string) string {
	fm := parseFrontmatter(content)
	return CheckBodyFormat(normalizeBody(content), fm.Description)
}
