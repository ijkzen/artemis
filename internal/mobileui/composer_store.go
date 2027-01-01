package mobileui

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile composer's durable store mirrors the desktop's composer.json
// shape next to the registry: each workspace's unsent draft (canonical text,
// mention document, model and agent picks), its sent prompt history, and the
// recent model picks. Drafts and history live only on this device.

const (
	mobileComposerStoreFile = "composer.json"
	mobileComposerStoreVer  = 1
	mobilePromptHistoryMax  = 30
	mobileStoreWorkspaces   = 64
	mobileDraftFlushDelay   = 350 * time.Millisecond
)

type mobileComposerDraftEntry struct {
	Text     string          `json:"text,omitempty"`
	Document json.RawMessage `json:"document,omitempty"`
	Model    string          `json:"model,omitempty"`
	Agent    string          `json:"agent,omitempty"`
}

type mobileComposerStoreDocument struct {
	Version int                                 `json:"version"`
	Drafts  map[string]mobileComposerDraftEntry `json:"drafts,omitempty"`
	History map[string][]string                 `json:"history,omitempty"`
	Recent  []string                            `json:"recent,omitempty"`
}

type mobileComposerStore struct {
	drafts  map[string]mobileComposerDraftEntry
	history map[string][]string
	recent  []string
	recency []string
}

func loadMobileComposerStore(path string) *mobileComposerStore {
	store := &mobileComposerStore{
		drafts:  map[string]mobileComposerDraftEntry{},
		history: map[string][]string{},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	var document mobileComposerStoreDocument
	if err := json.Unmarshal(data, &document); err != nil || document.Version != mobileComposerStoreVer {
		log.Printf("mobileui: the composer store %s is unreadable, starting empty", path)
		return store
	}
	for workspace, entry := range document.Drafts {
		store.drafts[workspace] = entry
		store.recency = append(store.recency, workspace)
	}
	for workspace, entries := range document.History {
		if len(entries) > mobilePromptHistoryMax {
			entries = entries[len(entries)-mobilePromptHistoryMax:]
		}
		store.history[workspace] = entries
	}
	store.recent = document.Recent
	return store
}

var mobileComposerStoreWriteMu sync.Mutex

func writeMobileComposerStore(path string, document mobileComposerStoreDocument) {
	mobileComposerStoreWriteMu.Lock()
	defer mobileComposerStoreWriteMu.Unlock()
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Printf("mobileui: save the composer store: %v", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		log.Printf("mobileui: save the composer store: %v", err)
	}
}

func (m *Mobile) saveComposerStore() {
	if m.composerStore == nil {
		return
	}
	store := m.composerStore
	if len(store.recency) > mobileStoreWorkspaces {
		keep := map[string]bool{}
		for _, workspace := range store.recency[:mobileStoreWorkspaces] {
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
		store.recency = store.recency[:mobileStoreWorkspaces]
	}
	document := mobileComposerStoreDocument{
		Version: mobileComposerStoreVer,
		Drafts:  make(map[string]mobileComposerDraftEntry, len(store.drafts)),
		History: make(map[string][]string, len(store.history)),
		Recent:  append([]string(nil), store.recent...),
	}
	for workspace, entry := range store.drafts {
		document.Drafts[workspace] = entry
	}
	for workspace, entries := range store.history {
		document.History[workspace] = append([]string(nil), entries...)
	}
	writeMobileComposerStore(m.composerStorePath, document)
}

func (m *Mobile) touchComposerScope(workspace string) {
	for i, key := range m.composerStore.recency {
		if key == workspace {
			m.composerStore.recency = append(m.composerStore.recency[:i], m.composerStore.recency[i+1:]...)
			break
		}
	}
	m.composerStore.recency = append([]string{workspace}, m.composerStore.recency...)
}

func (m *Mobile) applyComposerDraftEntry(workspace, text string, doc json.RawMessage, model, agent string) {
	if workspace == "" || m.composerStore == nil {
		return
	}
	m.composerStore.drafts[workspace] = mobileComposerDraftEntry{
		Text: text, Document: doc, Model: model, Agent: agent,
	}
	m.touchComposerScope(workspace)
	if m.drafts == nil {
		m.drafts = map[string]*mobileDraft{}
	}
	draft := m.drafts[workspace]
	if draft == nil {
		draft = &mobileDraft{}
		m.drafts[workspace] = draft
	}
	draft.text = text
	if model != "" {
		draft.model = model
	}
	m.saveComposerStore()
}

func (m *Mobile) deleteComposerDraftEntry(workspace string) {
	if m.composerStore == nil {
		return
	}
	delete(m.composerStore.drafts, workspace)
	m.saveComposerStore()
}

func (m *Mobile) draftAgent(workspace string) string {
	if draft := m.drafts[workspace]; draft != nil {
		return draft.agent
	}
	if m.composerStore != nil {
		return m.composerStore.drafts[workspace].Agent
	}
	return ""
}

func (m *Mobile) recordPrompt(workspace, text string) {
	text = strings.TrimSpace(text)
	if workspace == "" || text == "" || m.composerStore == nil {
		return
	}
	entries := m.composerStore.history[workspace]
	if len(entries) > 0 && entries[len(entries)-1] == text {
		return
	}
	entries = append(entries, text)
	if len(entries) > mobilePromptHistoryMax {
		entries = entries[len(entries)-mobilePromptHistoryMax:]
	}
	m.composerStore.history[workspace] = entries
	m.touchComposerScope(workspace)
	m.saveComposerStore()
}

func (m *Mobile) composerHistory() []string {
	if m.composerStore == nil {
		return nil
	}
	return append([]string(nil), m.composerStore.history[m.composerWorkspace()]...)
}

// syncComposerScope moves the composer between workspace scopes: the old
// scope's unsent text is saved before the new scope's saved draft loads.
// Sessions in one workspace share its composer scope, so hopping between
// two sessions of one project keeps the words already typed.
func (m *Mobile) syncComposerScope() {
	scope := m.composerWorkspace()
	isDraft := false
	if top, active := m.draftActive(); active && string(top.workspace) == scope {
		isDraft = true
	}
	if scope == m.composerScope {
		return
	}
	if old := m.composerScope; old != "" && !m.composer.sending {
		entry := m.composerStore.drafts[old]
		model, agent := entry.Model, entry.Agent
		if m.composerScopeDraft {
			model, agent = m.composer.model, m.draftAgent(old)
		}
		m.applyComposerDraftEntry(old, m.composer.prompt(), m.composer.DraftDocument(), model, agent)
	}
	m.composerScope = scope
	m.composerScopeDraft = isDraft
	m.composer.Reset()
	if scope == "" {
		return
	}
	if saved, ok := m.composerStore.drafts[scope]; ok {
		m.composer.RestoreDraft(saved.Text, saved.Document)
		if isDraft {
			m.composer.model = saved.Model
		}
	}
	if draft := m.drafts[scope]; draft != nil {
		m.composer.attachments = cloneAttachments(draft.attachments)
	}
}

func (m *Mobile) composerDraftDirty() bool {
	scope := m.composerScope
	if scope == "" || m.composerStore == nil {
		return false
	}
	saved, ok := m.composerStore.drafts[scope]
	if !ok {
		return m.composer.prompt() != ""
	}
	if saved.Text != m.composer.prompt() {
		return true
	}
	if m.composerScopeDraft {
		return saved.Model != m.composer.model || saved.Agent != m.draftAgent(scope)
	}
	return false
}

func (m *Mobile) flushComposerDraft() {
	if m.composerScope == "" || m.composer.sending || !m.composerDraftDirty() {
		return
	}
	model := ""
	if m.composerScopeDraft {
		model = m.composer.model
	}
	m.applyComposerDraftEntry(m.composerScope, m.composer.prompt(), m.composer.DraftDocument(),
		model, m.draftAgent(m.composerScope))
}

// DraftDocument serializes the editor's exact token structure for the store.
func (co *mobileComposer) DraftDocument() json.RawMessage {
	text := co.doc.Text()
	if text.Len() == 0 {
		return nil
	}
	data, err := text.MarshalJSON()
	if err != nil {
		return nil
	}
	return data
}

// RestoreDraft puts a saved draft back with its mention badges re-bound.
func (co *mobileComposer) RestoreDraft(text string, document json.RawMessage) {
	if len(document) > 0 {
		var restored richtext.Text
		if err := json.Unmarshal(document, &restored); err == nil {
			co.doc.SetText(clientui.ReattachPromptTokens(restored))
			n := co.doc.Text().Len()
			co.doc.SetSelection(n, n)
			return
		}
	}
	co.setPrompt(text)
}

// onKey handles the editor's local keys: Up and Down walk the recorded
// prompt history when the slash panel is not taking the keys.
func (co *mobileComposer) onKey(key ui.Key, mods ui.Modifiers) bool {
	if co.handleFileMentionKey(key, mods) {
		return true
	}
	switch key {
	case ui.KeyUp:
		if mods == 0 && !co.slashActive() {
			return co.recallHistory(-1)
		}
	case ui.KeyDown:
		if mods == 0 && !co.slashActive() {
			return co.recallHistory(1)
		}
	}
	return false
}

func (co *mobileComposer) recallHistory(step int) bool {
	if co.prompt() != "" && co.histIndex < 0 {
		return false
	}
	entries := co.historyEntries()
	if len(entries) == 0 {
		return false
	}
	if co.histIndex < 0 {
		if step > 0 {
			return false
		}
		co.histIndex = len(entries) - 1
	} else {
		next := co.histIndex + step
		switch {
		case next < 0:
			return true
		case next >= len(entries):
			co.histIndex, co.histSeen = -1, ""
			co.setPlainText("")
			return true
		default:
			co.histIndex = next
		}
	}
	entry := entries[co.histIndex]
	co.histSeen = entry
	co.setPrompt(entry)
	return true
}

func (co *mobileComposer) historyEntries() []string {
	if co.actions.History == nil {
		return nil
	}
	return co.actions.History()
}
