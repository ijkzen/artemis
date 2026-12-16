package ui

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The composer's durable store: each workspace's unsent draft (its text and
// model pick) and the prompts its composer sent, which the recall keys walk.
// It is the desktop's own file next to the registry — never in a server's
// state — and it holds no conversation content: a draft leaves with its send.

const (
	// composerStoreFile is the store's file name, next to the registry.
	composerStoreFile = "composer.json"
	// composerStoreVersion is the store document's version.
	composerStoreVersion = 1
	// promptHistoryLimit is how many prompts one workspace's history keeps.
	promptHistoryLimit = 30
	// composerStoreWorkspaces caps the workspaces the store keeps, pruned by
	// recency on save.
	composerStoreWorkspaces = 64
	// recentModelsLimit is how many models the store remembers, the
	// reference's recent list: the picks a later composer preselects.
	recentModelsLimit = 5
)

// composerDraftEntry is one workspace's saved draft: the text still in its
// composer, the model pick, and the agent profile a draft page holds. A
// session's model and agent live on the server, so its entry's values are
// the picks the next draft reopens with.
type composerDraftEntry struct {
	Text string `json:"text,omitempty"`
	// Document is the draft's exact structure — its mention tokens — as
	// the reference's drafts keep their editor state. A draft without one
	// restores from Text.
	Document json.RawMessage `json:"document,omitempty"`
	Model    string          `json:"model,omitempty"`
	Agent    string          `json:"agent,omitempty"`
}

// composerStoreDocument is the store's on-disk shape.
type composerStoreDocument struct {
	Version int                           `json:"version"`
	Drafts  map[string]composerDraftEntry `json:"drafts,omitempty"`
	History map[string][]string           `json:"history,omitempty"`
	// Recent is the models the user picked, most recent first, across
	// workspaces: a draft with no pick of its own preselects the newest one
	// that is still usable.
	Recent []string `json:"recent,omitempty"`
}

// composerStore is the loaded store. The desktop owns it on the UI thread;
// a save snapshots it and writes the copy off-thread.
type composerStore struct {
	drafts  map[string]composerDraftEntry
	history map[string][]string
	recent  []string
	// recency lists the workspaces touched, most recent first, so a save
	// can prune the store's oldest workspaces.
	recency []string
}

// loadComposerStore reads the store file. A missing, unreadable, or
// foreign-version file starts an empty store: the drafts are a convenience,
// never a truth.
func loadComposerStore(path string) *composerStore {
	store := &composerStore{
		drafts:  map[string]composerDraftEntry{},
		history: map[string][]string{},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	var document composerStoreDocument
	if err := json.Unmarshal(data, &document); err != nil || document.Version != composerStoreVersion {
		log.Printf("ui: the composer store %s is unreadable, starting empty", path)
		return store
	}
	for workspace, entry := range document.Drafts {
		store.drafts[workspace] = entry
		store.recency = append(store.recency, workspace)
	}
	for workspace, entries := range document.History {
		if len(entries) > promptHistoryLimit {
			entries = entries[len(entries)-promptHistoryLimit:]
		}
		store.history[workspace] = entries
	}
	store.recent = document.Recent
	return store
}

// composerStoreWriteMu serializes the store file's writes: two rapid saves
// must not interleave their bytes.
var composerStoreWriteMu sync.Mutex

// writeComposerStore writes the document, as the preference file is written.
func writeComposerStore(path string, document composerStoreDocument) {
	composerStoreWriteMu.Lock()
	defer composerStoreWriteMu.Unlock()
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Printf("ui: save the composer store: %v", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		log.Printf("ui: save the composer store: %v", err)
	}
}

// composerWorkspace is the workspace the composer drafts for: the open
// draft's project, else the open session's.
func (d *Desktop) composerWorkspace() string {
	if d.draftWorkspace != "" {
		return d.draftWorkspace
	}
	if _, proj, ok := d.activeSession(); ok {
		return string(proj.Session.WorkspaceID)
	}
	return ""
}

// touchComposerScope moves a workspace to the recency list's front.
func (d *Desktop) touchComposerScope(workspace string) {
	for i, key := range d.composerStore.recency {
		if key == workspace {
			d.composerStore.recency = append(d.composerStore.recency[:i], d.composerStore.recency[i+1:]...)
			break
		}
	}
	d.composerStore.recency = append([]string{workspace}, d.composerStore.recency...)
}

// applyComposerDraftEntry records one workspace's draft in the store and its
// in-memory mirror, then schedules the write.
func (d *Desktop) applyComposerDraftEntry(workspace, text, model, agent string) {
	if workspace == "" {
		return
	}
	d.composerStore.drafts[workspace] = composerDraftEntry{Text: text, Model: model, Agent: agent}
	d.touchComposerScope(workspace)
	if draft := d.drafts[workspace]; draft != nil {
		draft.text = text
		if model != "" {
			draft.model = model
		}
		if agent != "" {
			draft.agent = agent
		}
	}
	d.saveComposerStore()
}

// pushRecentModel remembers one model pick, most recent first. A level
// variant is not a pick of its own: the effort slider's references leave the
// list alone.
func (d *Desktop) pushRecentModel(reference string) {
	d.composerStore.recent = clientui.PushRecentModel(d.composerStore.recent, reference, recentModelsLimit)
	d.saveComposerStore()
}

// rememberedModels is the remembered picks, most recent first. The copy
// keeps a caller from aliasing the store's slice.
func (d *Desktop) rememberedModels() []string {
	return append([]string(nil), d.composerStore.recent...)
}

// saveComposerStore prunes the store, snapshots it, and writes the copy off
// the UI thread.
func (d *Desktop) saveComposerStore() {
	store := d.composerStore
	if len(store.recency) > composerStoreWorkspaces {
		keep := map[string]bool{}
		for _, workspace := range store.recency[:composerStoreWorkspaces] {
			keep[workspace] = true
		}
		for workspace := range store.drafts {
			if !keep[workspace] {
				delete(store.drafts, workspace)
			}
		}
		for workspace := range store.history {
			if !keep[workspace] {
				delete(store.history, workspace)
			}
		}
		store.recency = store.recency[:composerStoreWorkspaces]
	}
	document := composerStoreDocument{
		Version: composerStoreVersion,
		Drafts:  make(map[string]composerDraftEntry, len(store.drafts)),
		History: make(map[string][]string, len(store.history)),
		Recent:  append([]string(nil), store.recent...),
	}
	for workspace, entry := range store.drafts {
		document.Drafts[workspace] = entry
	}
	for workspace, entries := range store.history {
		document.History[workspace] = append([]string(nil), entries...)
	}
	// The write is synchronous, as the preference file's is: the store is
	// a few kilobytes, and an off-thread write would race a test's temp
	// directory cleanup behind a crash.
	writeComposerStore(d.composerStorePath, document)
}

// recordPrompt appends one sent prompt to its workspace's history,
// collapsing a consecutive repeat and keeping the newest 30.
func (d *Desktop) recordPrompt(workspace, text string) {
	text = strings.TrimSpace(text)
	if workspace == "" || text == "" {
		return
	}
	entries := d.composerStore.history[workspace]
	if len(entries) > 0 && entries[len(entries)-1] == text {
		return
	}
	entries = append(entries, text)
	if len(entries) > promptHistoryLimit {
		entries = entries[len(entries)-promptHistoryLimit:]
	}
	d.composerStore.history[workspace] = entries
	d.touchComposerScope(workspace)
	d.saveComposerStore()
}

// composerHistory is the open workspace's recorded prompts, oldest first.
func (d *Desktop) composerHistory() []string {
	workspace := d.composerWorkspace()
	if workspace == "" {
		return nil
	}
	return append([]string(nil), d.composerStore.history[workspace]...)
}

// draftFlushDelay is how long the view waits after a draft change before it
// writes the store, as the reference debounces its drafts.
const draftFlushDelay = 350 * time.Millisecond

// syncComposerScope moves the composer between workspace scopes: the old
// scope's text goes back to its draft, the new scope's comes in. It runs in
// the view build — and at the shell's own scope changes — so a session that
// is still syncing picks its draft up when the projection lands. A send in
// flight keeps its own values: the send chain restores them.
func (d *Desktop) syncComposerScope() {
	scope := d.composerWorkspace()
	if scope == d.composerScope {
		return
	}
	if old := d.composerScope; old != "" && !d.composer.sending {
		entry := d.composerStore.drafts[old]
		d.applyComposerDraftEntry(old, d.composer.prompt(), entry.Model, entry.Agent)
	}
	d.composerScope = scope
	d.composer.Reset()
	if scope == "" {
		return
	}
	if saved, ok := d.composerStore.drafts[scope]; ok {
		d.composer.RestoreDraft(saved.Text, saved.Document)
		if scope == d.draftWorkspace {
			// The draft page's picks are the composer's own pending choices;
			// a session's model comes from the server.
			d.composer.model = saved.Model
		}
	}
}

// composerDraftDirty reports whether the live scope's draft left the store.
func (d *Desktop) composerDraftDirty() bool {
	workspace := d.composerWorkspace()
	if workspace == "" {
		return false
	}
	saved, ok := d.composerStore.drafts[workspace]
	if !ok {
		return d.composer.prompt() != ""
	}
	if saved.Text != d.composer.prompt() {
		return true
	}
	if d.draftWorkspace == workspace {
		model, agent := "", ""
		if draft := d.currentDraft(); draft != nil {
			model, agent = draft.model, draft.agent
		}
		return saved.Model != model || saved.Agent != agent
	}
	return false
}

// flushComposerDraft persists the live scope's draft when it left the
// store. A session's model is not touched: it lives on the server.
func (d *Desktop) flushComposerDraft() {
	workspace := d.composerWorkspace()
	if workspace == "" {
		return
	}
	model, agent := "", ""
	if d.draftWorkspace == workspace {
		if draft := d.currentDraft(); draft != nil {
			model, agent = draft.model, draft.agent
		}
	}
	if saved, ok := d.composerStore.drafts[workspace]; ok &&
		saved.Text == d.composer.prompt() && saved.Model == model && saved.Agent == agent {
		return
	}
	d.applyComposerDraftEntry(workspace, d.composer.prompt(), model, agent)
}
