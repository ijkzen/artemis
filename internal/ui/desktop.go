package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/version"
)

// DefaultDesktopPaths returns the desktop's own files: the registry, the
// navigation save state, and the managed child's state directory, under the
// platform's per-user application data directory. A manually started
// server's state directory is never shared with the managed child's.
func DefaultDesktopPaths() (registry, saveState, serverState string, err error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", "", "", fmt.Errorf("ui: locate the desktop data directory: %w", err)
	}
	home := filepath.Join(base, "artemis", "desktop")
	return filepath.Join(home, "registry.json"),
		filepath.Join(home, "savestate.json"),
		filepath.Join(home, "server"),
		nil
}

// DesktopConfig configures the desktop shell.
type DesktopConfig struct {
	// RegistryPath and SaveStatePath name the desktop's two durable files.
	// Defaults come from DefaultDesktopPaths.
	RegistryPath  string
	SaveStatePath string
	// Managed is the managed child's configuration. An empty Binary skips
	// the managed child entirely (tests attach their own server).
	Managed ManagedConfig
	// TokenForManaged reads the managed child's local token. The default
	// reads <state>/local-token, the file the server secures.
	TokenForManaged func() (string, error)
	// PickFiles replaces the attachment picker and its uploads (tests
	// inject): its files land as chips at once.
	PickFiles func() ([]AttachedFile, error)
	// ConfirmWorkspaceDelete replaces the destructive workspace confirmation.
	ConfirmWorkspaceDelete func() bool
	// PickArchive replaces the session-import archive picker (tests inject):
	// it names one export zip's path, or reports the picker's cancellation.
	PickArchive func() (string, bool)
	// Commands and Models feed the composer's slash and model catalogs.
	Commands func() []SlashCommand
	Models   func() []ModelOption
	// Secrets stores the servers' device tokens, relay tickets, and
	// remembered relay enrollment keys outside the registry. Nil uses the
	// desktop's private 0600 file beside the registry (never the OS
	// keychain, ADR-0029; ARTEMIS_SECRETS_FILE overrides its path); tests
	// inject a memory store.
	Secrets clientcore.TokenStore
	// ConfirmQuit asks the user before an exit that would interrupt work.
	// Nil uses the app's dialog.
	ConfirmQuit func() bool
	// TerminalFactory builds one terminal renderer for an attached PTY
	// socket. Nil uses MyGo's terminal renderer, falling back to the
	// minimal VT grid when the native terminal library is unavailable;
	// tests inject their own factory.
	TerminalFactory func(conn io.ReadWriteCloser) (TerminalWidget, error)
	// Notify posts one attention notification: the ID a click routes back
	// through, the title, the body that names the kind alone, and the
	// click's action. Nil uses the platform's notifications; tests inject
	// their own.
	Notify Notifier
	// OnDeepLink handles one artemis:// URL. Nil uses the shell's pairing
	// confirmation; tests inject their own handler.
	OnDeepLink func(link string)
	// ClipboardFiles reads the clipboard's file list. Nil uses MyGo's
	// clipboard; tests inject their own.
	ClipboardFiles func() ([]string, error)
	// ClipboardImage reads the clipboard's image bytes, ok=false when the
	// clipboard holds none. Nil uses MyGo's clipboard; tests inject their
	// own.
	ClipboardImage func() ([]byte, bool)
}

// Desktop is the desktop client shell: one memory-only client core, the
// managed child, the one main window that also hosts the Settings page, and
// a tray. It never resumes work, never persists a draft, and treats the
// server as the only source of truth: conversations, drafts, and scroll
// positions live in memory alone.
type Desktop struct {
	cfg          DesktopConfig
	core         *clientcore.Core
	registry     *clientcore.Registry
	saveState    *clientcore.SaveStateFile
	navSaveWG    sync.WaitGroup
	secretsStore clientcore.TokenStore
	managed      *ManagedServer

	win  *mygo.Window
	tray *mygo.Tray

	transcript *transcript
	composer   *composer

	// viewMu serializes view builds with inline callbacks in windowless tests.
	viewMu sync.Mutex
	// nav is the shell's navigation. The view builds on the UI thread and
	// the lifecycle calls come from hooks and goroutines, so mu guards it.
	mu          sync.Mutex
	filter      string
	filterOpen  bool
	sidebarOpen bool
	// paneOpen is the side pane's open flag: the menu callback and the
	// toggles write it under mu, and the view reads it per build. The
	// pane's tabs, active index, and per-workspace memory below are
	// UI-thread state, as the reference keeps them: they are not saved.
	// panePercent is the pane's saved width, a percentage of the body,
	// written by the split on the UI thread alone; panePercentShown and
	// panePercentAt debounce its preference write. reviewScope is the
	// review select's binding.
	paneOpen         bool
	panePercent      float32
	paneSplitMounted bool
	panePercentShown float32
	panePercentAt    time.Time
	paneTabs         []string
	paneActive       int
	paneTabsByWS     map[string][]string
	paneActiveByWS   map[string]int
	paneWorkspace    string
	// paneW is the settled pane card's inner content width measured the
	// frame before, for the strip's tab math. UI-thread state.
	paneW                float32
	panePlusPinned       bool // UI-thread "+" pin hysteresis (clientui)
	overviewOpen         bool // UI-thread tab overview popover state
	overviewQuery        string
	overviewFocus        bool
	paneOpenedAt         map[string]map[string]int64    // ws -> kind -> unix ms, under mu
	recentClosedPaneTabs map[string][]paneClosedPaneTab // ws -> newest first, under mu
	kanbanByWS           map[string]*desktopKanbanState // ws -> kanban state, under mu
	kanbanModalWS        string                         // workspace owning open kanban dialogs, under mu
	reviewScope          string
	terminalOpen         bool
	quitting             bool
	activeServerID       string
	activeSessionID      string
	serverNames          map[string]string

	// shownSession and shownRevision mirror what the transcript last
	// rendered: a session change or a core revision bump replaces the rows.
	// shownWorkspace and shownSummarySeen track the workspace of the open
	// session once its summary is listed, so an external delete of that
	// session can return the shell to its workspace draft.
	shownSession     string
	shownRevision    uint64
	shownSummarySeen bool
	shownWorkspace   string
	// sessionOpenFor and sessionOpenSince bound how long the empty state
	// reports a selected session as opening before offering a retry. The
	// timer nudges a repaint at the deadline even when no core event lands.
	// Touched on the UI thread under viewMu; sessionOpenFor != "" while a
	// session is selected.
	sessionOpenFor   string
	sessionOpenSince time.Time
	sessionOpenTimer *time.Timer
	// restoredSessionID names a session opened by restoreNavigation that
	// has not synced or failed yet. Only such a restore-origin open auto-falls
	// back to a draft on a terminal sync error; a manual selection stays put
	// with the error and its retry control. Guarded by mu.
	restoredSessionID string

	// The dock's state, all under mu: the shown ask's ID (empty when no
	// ask waits), its memory-only input draft, the transient
	// handled-elsewhere notice, and the asks this shell itself replied to —
	// the marks that keep an own reply from reading as handled elsewhere.
	// The draft is also touched by the dock's own inputs, which run on the
	// UI thread alone.
	sheetAsk    string
	sheetDraft  *clientui.QuestionDraft
	sheetNotice string
	sheetSent   map[string]bool

	// The approval dock's state, all under mu and touched on the UI thread
	// alone: the selected row (an option index, or the options' count for
	// the feedback row), the roving focus request (the selected row plus
	// one, zero when nothing holds focus), the command and diff previews'
	// open flags, and the reply error the dock shows until the next
	// attempt.
	approvalSel         int
	approvalFocus       int
	approvalCommandOpen bool
	approvalFileOpen    bool
	sheetError          string

	// The question dock's keyboard state, under mu like the rest: the
	// marked row (an option index, or the options' count for the free-text
	// row; zero marks nothing, as the reference starts unmarked) and the
	// roving focus request.
	questionCursor int
	questionFocus  int

	// The right panel's Files tab state: one tree per workspace, dropped on a
	// session or server change. panelWorkspace lets the project sidebar open
	// files without a session. The tree's own nodes are UI-thread state; mu
	// guards the pointer swap.
	filesPanel     *panelFiles
	panelWorkspace string
	// filesTreeWidth is the Files tab's directory-pane width, written by
	// the split on the UI thread alone.
	filesTreeWidth float32

	// The attachment viewers' state: the open lightbox's gallery and zoom
	// (UI-thread state, all mutations on the UI thread via onMain), and
	// the attachment preview tabs' fetch state under the pane's memory.
	attViewerGen     int
	attLightboxOpen  bool
	attLightboxIndex int
	attItems         []clientui.LightboxItem
	attRefs          []attachmentRef
	attLightbox      clientui.LightboxState
	paneAtt          map[string]*paneAttachment
	// imgStore caches transcript image thumbnails and recently fetched raw
	// bytes so opening a thumbnail in the lightbox reuses its download.
	imgStore *clientui.ImageStore
	// paneFiles holds the fetch state of open workspace file preview tabs,
	// keyed by workspace ID + NUL + relative path (mu-guarded map; fields on UI thread).
	paneFiles map[string]*paneWorkspaceFile

	// The review tab's fetch state, one per session, under mu: the fetch
	// goroutine reports back through onMain, and the busy mark keeps a
	// re-entry from starting a second fetch per session.
	reviewBySession map[string]*reviewState
	reviewBusy      map[string]bool

	// The terminal panel's tabs across workspaces, each workspace's active
	// tab, the one-list-fetch-per-open marks, creates in flight, and the
	// last failure per workspace. The tabs' widgets are UI-thread state;
	// mu guards the slice and the maps. terminalPercent is the panel's
	// saved height, a percentage of the content column, written by the
	// split on the UI thread alone.
	terminals         []*terminalTab
	terminalsActive   map[string]string
	terminalsTried    map[string]bool
	terminalsCreating map[string]bool
	terminalsFailed   map[string]terminalFailure
	terminalFocus     bool
	terminalSeq       int64
	// terminalFraction is the panel's animated share of the content column
	// (0 closed, 1 at its saved height), and terminalColumnH the column's
	// height measured the frame before; both are UI-thread state.
	terminalFraction float32
	terminalColumnH  float32
	// terminalSettling marks the open animation, whose end remounts the
	// panel in its split and gives the terminal the keyboard again.
	terminalSettling      bool
	terminalPercent       float32
	terminalPercentShown  float32
	terminalPercentAt     time.Time
	terminalTabChoice     int
	terminalTabChoiceSeen int

	// paging is the shell's side of the transcript's load-earlier paging,
	// in entries of the open session's projection. The view builds and the
	// pages load on the UI thread alone.
	paging transcriptPaging
	// contentWidth is the content column's width measured the frame before,
	// for the transcript's wide layout and its query map.
	contentWidth float32
	// transcriptCopied names the transcript rows whose copy just succeeded,
	// with the sequence that clears the confirmation.
	transcriptCopied  map[string]bool
	transcriptCopySeq uint64

	// The failure banner above the composer: the dismissals this shell
	// remembers, the failure currently rendered, the open details dialog,
	// and the transient copy confirmation. UI-thread state.
	failureDismissed []string
	failureKey       string
	failureDetails   bool
	failureCopied    bool
	failureCopySeq   uint64

	// The job-output dialog opened from an activity row: its state is
	// UI-thread only like the failure banner's.
	jobOutput desktopJobOutput

	// Subagent side pane tabs: paneSubagentTitles lives under mu with the
	// pane tab sets; paneTranscripts is UI-thread only like the terminal tabs.
	paneSubagentTitles map[string]string
	paneTranscripts    map[string]*paneSubagentState

	// The sidebar's row state, UI-thread only: collapsed projects, stable
	// per-row menu state, inline editors, delete confirmation dialogs and
	// action feedback.
	wsCollapsed        map[string]bool
	wsMenuOpen         map[string]*bool
	wsDelete           clientcore.Workspace
	wsDeleteOpen       bool
	heldQueueSend      heldQueueSendState
	sessionRename      string
	sessionRenameDraft string
	sessionDelete      groupSession
	sessionDeleteOpen  bool
	wsLimit            map[string]int
	projectsCollapsed  bool
	tasksCollapsed     bool
	sessionCreating    bool
	worktreeState      desktopWorktreeUI
	serverMenuOpen     bool
	sidebarError       string
	sidebarNotice      string
	sidebarNoticeSeq   uint64

	// The new-session drafts, UI-thread only: one per workspace, keyed by
	// workspace ID. draftWorkspace names the open draft (empty when none);
	// a draft's first prompt creates the server session. titleHints are the
	// provisional row titles — the first message's excerpt — until the
	// server's generated title arrives.
	draftWorkspace string
	drafts         map[string]*draftConversation
	titleHints     map[string]string

	// The composer's durable store, loaded at start: each workspace's draft
	// text and model pick plus the prompts its recall walks. composerScope
	// is the workspace the composer is loaded for, and composerFlushPending
	// marks the debounced draft write the view scheduled.
	composerStore        *composerStore
	composerStorePath    string
	composerScope        string
	composerFlushPending bool

	// editorID is the opaque identity this desktop's queue edit locks carry,
	// generated once and saved with the prefs.
	editorID string

	// clipboardReady gates the native clipboard reads on the app's main
	// loop, which startApp brings up; tests inject the clipboard instead.
	clipboardReady bool

	// models is the composer model picker's data: the server's merged
	// catalog, fetched once the attachment is live. The config's injection
	// wins when present.
	models []ModelOption
	// modelsGeneration bumps whenever the fetched model catalog is replaced;
	// resolvedModels caches server-authoritative default model pairs per
	// (workspace, session, agent, config revision, modelsGeneration).
	modelsGeneration uint64
	resolvedModels   clientui.ModelResolutionStore

	// commands are the slash menu's entries per workspace, fetched over the
	// commands endpoint once a focused session names its workspace, and
	// commandsTried marks the workspaces a fetch was attempted for: the mark
	// goes on before the fetch leaves, so a view rebuild during the fetch
	// does not start a second one, and a failed fetch takes the mark back
	// off so a later session switch retries the workspace. The config's
	// injection wins when present.
	commands      map[string][]SlashCommand
	commandsTried map[string]bool
	// compacting names the sessions with a manual compaction request in
	// flight, so a second /compact click does not race the first.
	compacting map[string]bool

	// skills are the slash panel's skills section per workspace, fetched
	// over the skills endpoint beside the commands, and skillsTried marks
	// the workspaces a fetch was attempted for, under the same discipline
	// as commandsTried: the mark goes on before the fetch leaves, and a
	// failed fetch takes the mark back off so a later session switch
	// retries the workspace.
	skills      map[string][]SkillOption
	skillsTried map[string]bool

	// modelsTried marks the servers a model-catalog fetch was attempted
	// for, under the same discipline as commandsTried: the mark goes on
	// before the fetch leaves, so a re-entry during the fetch does not
	// start a second one, and a failed fetch takes the mark back off, so
	// the next attach retries the server. modelsWorkspace is the workspace
	// the live list was fetched for — the composer's session's or draft's —
	// so a workspace change refetches the project's own overlay.
	modelsTried     map[string]bool
	modelsWorkspace string

	// settingsOpen carries the Settings page's presence in the main window,
	// and settingsNav the page's selected category; addServer is its add
	// form: memory-only, the token never reaching disk except
	// through the secret store. The form's fields are owned by the UI thread
	// — the text inputs write through their pointers — so the add worker
	// only leaves a note here for the view to apply on its next build.
	settingsOpen bool
	settingsNav  int
	// settingsSearchOpen holds the settings search dialog, and the
	// settings…SelectOpen fields the three shared selects' popups; all are
	// owned by the UI thread. settingsFocus tracks the one text field that
	// holds the focus, so a settings field can save on losing it.
	settingsSearchOpen  bool
	settingsSearchQuery string
	settingsSearchFocus bool
	// settingsJumpKey/At carry the search jump's highlight target: the row
	// the jump landed on, flashed for the window; settingsJumpScrolled makes
	// the scroll a once-per-jump gesture. At and Scrolled are under mu; the
	// key rides with them.
	settingsJumpKey          string
	settingsJumpAt           time.Time
	settingsJumpScrolled     bool
	settingsThemeSelectOpen  bool
	settingsLocaleSelectOpen bool
	settingsFocus            string
	// The MCP page's owned state, all UI thread: the search query, the
	// refresh spinner, the per-row failure popovers, the form view — the
	// fields, its kind select, the JSON mode, the disclosure, and the
	// delete confirmation.
	mcpQuery           string
	mcpRefreshing      bool
	mcpFailureOpen     map[string]*bool
	mcpFormSelectOpen  bool
	mcpFormVersionOpen bool
	mcpForm            mcpFormState
	mcpFormJSONText    string
	mcpFormOpen        bool
	mcpFormEdit        string
	mcpFormJSON        bool
	mcpFormAdvanced    bool
	mcpFormBusy        bool
	mcpFormErr         string
	mcpDeleteOpen      bool
	mcpDeleteName      string
	mcpDeleteBusy      bool
	// The MCP resources dialog: the open server's listing, its fetch
	// outcome, and the read's result. The listing and read run off the UI
	// thread and land under mu; the open state rides it.
	mcpResourcesOpen   string
	mcpResourcesServer *clientcore.ServerCore
	mcpResourcesWS     string
	mcpResources       []mcpResourceRow
	mcpResourcesErr    string
	mcpResourcesTried  bool
	mcpResourceRead    *mcpResourceContent
	mcpResourceReadErr string
	mcpResourceReading string
	// automationsOpen shows the scheduled-task page in the main content
	// area; automations owns its state and runs through the shared clientui
	// controller.
	automationsOpen bool
	automations     *clientui.AutomationsController
	// SSH bootstrap dialog: form bindings are UI-thread owned; task state
	// lives in the clientcore task and workers repaint via onMain.
	sshOpen             bool
	sshForm             clientui.SSHFormDraft
	sshFormErr          error
	sshRunErr           error
	sshTask             clientui.SSHTaskRunner
	sshSeq              uint64
	sshKeySeq           uint64
	sshKeyBusy          bool
	sshKnownHosts       *clientcore.SSHKnownHosts
	sshRelayURL         string
	sshRelayKey         string
	sshRememberRelayKey bool
	sshSyncOpen         bool
	sshSyncLoaded       bool
	sshSyncSrcCount     int
	sshSyncLocalKeys    int
	sshSyncPhase        string
	sshSyncPrevCore     *clientcore.ServerCore
	sshSyncSrcCore      *clientcore.ServerCore
	sshSyncSrcName      string
	sshSyncDstCore      *clientcore.ServerCore
	sshSyncReport       *clientcore.SSHProviderSyncReport
	sshSyncErr          string
	sshSyncKeys         []sshSyncKeyEntry
	sshSyncSeq          uint64
	sshSyncCancel       context.CancelFunc
	sshSyncInspectFn    func(context.Context, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (int, int, error)
	sshSyncRunFn        func(context.Context, *clientkit.Connection, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (*clientcore.SSHProviderSyncReport, error)
	sshSyncSaveFn       func(context.Context, *clientkit.Connection, map[string]string) (int, error)
	sshSyncDirsFn       func() []string
	sshRelayFor         string
	sshKeyboardID       uint64
	sshKeyboardVals     []string
	sshTaskFactory      func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error)
	sshOpenFile         func(mygo.OpenDialogOptions) ([]string, error)
	sshConfigEntries    []clientcore.SSHConfigEntry
	sshConfigPath       string // optional test override; empty = ~/.ssh/config
	sshConfigHome       string // optional test override for ~ expansion
	sshConfigLoadedFor  string
	sshConfigLoading    bool
	sshConfigSelected   string
	sshConfigOpen       bool
	sshConfigSeq        uint64
	sshKeyPending       bool
	sshKeyPendingPEM    string
	sshKeyPendingName   string
	sshKeyPendingErr    bool
	pastePairOpen       bool
	pastePairLink       string
	pastePairErr        string
	inviteOpen          bool
	renameOpen          bool
	renameErr           string
	renameValue         string
	renameServerID      string
	renameDeviceID      string
	removeServerOpen    bool
	removeServerID      string
	removeDeviceOpen    bool
	removeDeviceRevoked bool
	removeDeviceID      string
	removeDeviceName    string
	// The relay dialog: opens by reading the server's current stanza into
	// relaySaved. A configured stanza shows read-only fields until Edit;
	// a successful submit returns the form to read-only with the new values.
	// Form bindings are UI-thread owned; worker outcomes land under mu.
	relayOpen     bool
	relayForm     relayForm
	relaySaved    clientkit.RelayStanzaInfo
	relayEditing  bool
	relayLoading  bool
	relayLoaded   bool
	relayClearAsk bool
	relayLoadSeq  uint64
	relayBusy     bool
	relayErr      string
	relayNote     string

	// prefs are the desktop's own presentation preferences: the appearance
	// and whether attention intents post notifications. They are read once
	// at start and written on change.
	prefs desktopPrefs
	// prefsPath is the preference file's location.
	prefsPath string
	// updater manages desktop auto-update checks and staged installs; created
	// lazily or in NewDesktop before startDesktopUpdates launches its loop.
	updater *desktopUpdater
	// updateModalOpen and updateModalVersion are UI-thread modal state for the
	// post-download upgrade prompt.
	updateModalOpen    bool
	updateModalVersion string
	// notifyLogPath is the notification failures' log beside the prefs.
	notifyLogPath string

	// pairConfirm is the deep link's pending pairing confirmation, shown as
	// a modal dialog over the main window. Its fields are guarded by mu.
	pairConfirm *pairConfirm

	// The Settings pages' fetched data and in-flight marks, under mu; the
	// pages' forms are owned by the UI thread.
	//
	// servers: the paired devices and the minted pairing link with its
	// code, per server.
	serverDevices map[string][]deviceRow
	devicesTried  map[string]clientcore.FetchGate
	devicesErr    string
	pairLinks     map[string]string
	pairCodes     map[string]string
	pairBusy      bool
	pairErr       string
	pairKind      string // flavor ("direct" or "relay") of the current invite mint
	// Invite dialog QR cache and copy feedback: mint sequences guard worker
	// results; copy times live on the Context clock (c.Now()).
	pairMintSeq      uint64
	inviteQRSrc      string
	inviteQR         [][]bool
	inviteQRErr      string
	inviteCopyLinkAt time.Time
	inviteCopyCodeAt time.Time
	inviteCopyLinkSq uint64
	inviteCopyCodeSq uint64
	inviteCopyErr    string
	inviteLinkSeed   string
	inviteCodeSeed   string

	// providers: the redacted list, the split view's selection, the open
	// editor's document, the provider's models, and the notes the workers
	// leave. The page's forms are UI-thread owned; the fetched data is under
	// mu.
	providers                  []providerRow
	providersTried             map[string]clientcore.FetchGate
	providersErr               string
	providersNote              string
	openProvider               string
	providerDoc                *providerDocState
	providerDocErr             string
	providerDocLoading         bool
	providerDocLoadingID       string
	providerSearch             string
	providerCreating           bool
	providerReturn             string
	providerCreate             providerCreateForm
	providerCreateRevision     string
	providerCreateErr          string
	providerCreateField        string
	providerCreateBusy         bool
	providerCreateFocus        bool
	providerModels             []providerModelRow
	providerModelsRevision     string
	providerDocFetchedStamp    int64
	providerModelsFetchedStamp int64
	providerModelsErr          string
	providerModelsLoading      bool
	providerModelsExpanded     bool
	providerSaving             bool
	providerSaveQueued         bool
	providerSent               providerForm
	providerFeedback           *providerFeedback
	providerFeedbackToken      int
	providerIdleToken          int
	providerProtocolOpen       bool
	providerDraftDiscardOpen   bool
	providerCredentialVisible  bool
	providerConfirm            *providerConfirm
	providerConfirmOpen        bool

	// modelOpen and modelDialog are the add/edit-model modal; modelConfirm
	// is the pending delete or reset.
	modelOpen        bool
	modelDialog      modelDialogState
	modelConfirm     *modelConfirm
	modelConfirmOpen bool

	// providerCredReset is the mark a stored credential leaves for the
	// view, which clears the credential field before it binds.
	providerCredReset bool

	// The config values the composer's model picker and the Agents page's
	// defaults card resolve through: the default model and each agent's own
	// model. Fetched once per server at attach, beside the model catalog.
	// configDefaultErr is the last defaults write's failure, read by the card.
	//
	// configDefaultsRevision is the revision of the answer last applied —
	// the defaults card refetches once the feed reports a newer one — and
	// configDefaultsFetching holds a read in flight, so the card starts one
	// per revision change rather than one per frame; a call that lands
	// during a read is owed one follow-up (configDefaultsDirty) instead, so
	// no answer ever lands over a newer one. configDefaultWrites counts the
	// defaults writes issued and configDefaultSettled the ones that returned:
	// a read that left with a write still out may predate it, so it stamps
	// the revision without applying, and the write's own read applies.
	configDefaultModel         string
	configPromptPrediction     *bool
	configAgents               map[string]string
	configDefaultErr           string
	configDefaultNote          string
	configDefaultsRevision     string
	configDefaultsFetchedStamp int64
	configDefaultsFetching     bool
	configDefaultsDirty        bool
	configDefaultWrites        uint64
	configDefaultSettled       uint64

	// The General page's select choices, owned by the UI thread: each is a
	// pointer the select writes through, so a change applies once.
	settingsTheme  *string
	settingsLocale *string
	mcpList        []mcpRow
	mcpTried       map[string]clientcore.FetchGate
	mcpErr         string
	// restartSeen is the restart mark each server's notice was shown for.
	restartSeen map[string]int64

	// The Agents page's resolved profiles, fetched once per workspace, and
	// its form and dialogs, owned by the UI thread like the servers' forms.
	agentList       map[string][]agentView
	agentTried      map[string]clientcore.FetchGate
	agentErr        string
	agentQuery      string
	agentForm       agentEditForm
	agentFormOpen   bool
	agentFormEdit   string
	agentFormBusy   bool
	agentFormErr    string
	agentSelectOpen bool
	agentRowMenus   map[string]*boolRef
	// agentModelPickers holds one popover open flag and ModelPickerState per
	// override row ("row:<workspace>/<id>") and for the form ("form"). UI-thread
	// only, like agentRowMenus.
	agentModelPickers map[string]*agentModelPickerUI
	// agentToolsOpen holds stable *bool open pointers per usage group and
	// agent ID for CollapsibleBase's animated tool-list disclosures.
	agentToolsOpen  map[string]*bool
	agentDeleteOpen bool
	agentDeleteID   string
	agentDeleteBusy bool

	// The Commands page's resolved definitions, fetched once per workspace,
	// and its form and dialogs, owned by the UI thread like the agents'.
	commandList           map[string][]commandView
	commandTried          map[string]clientcore.FetchGate
	commandErr            string
	commandScope          string
	commandSearch         string
	commandSelectOpen     bool
	commandForm           commandEditForm
	commandFormOpen       bool
	commandFormEdit       string
	commandFormBusy       bool
	commandFormErr        string
	commandFormSelectOpen bool
	commandDeleteOpen     bool
	commandDeleteID       string
	commandDeleteBusy     bool

	// The Skills page's resolved catalog, fetched once per workspace, and
	// its scope filter, detail, create, and delete dialogs, owned by the UI
	// thread like the agents' forms.
	skillList        map[string][]skillView
	skillTried       map[string]clientcore.FetchGate
	skillErr         string
	skillDiagnostics []skillDiagnostic
	skillScope       string
	skillSelectOpen  bool
	skillSearch      string
	skillDetailID    string
	skillDetailOpen  bool
	skillDeleteOpen  bool
	skillDeleteID    string
	skillDeleteBusy  bool
	skillFormOpen    bool
	skillForm        skillCreateForm
	skillFormBusy    bool
	skillFormErr     string
	skillFormTried   bool
	skillDiagOpen    bool

	// The Projects page. workspaceFormOpen replaces the listing with the
	// third-level create ProjectEditor page (d.projectEditor holds its
	// unsaved draft); workspaceSelected selects a row for its overview.
	workspaceSelected     string
	workspaceBusy         bool
	workspaceErr          string
	workspaceNote         string
	workspaceImportBusy   bool
	workspaceOverview     *clientcore.WorkspaceOverview
	workspaceOverviewGate clientcore.FetchGate
	workspaceFormOpen     bool
	// projectEditor is the active ProjectEditor draft (dialog or page); nil
	// when neither editor is open. projectEditorGen invalidates stale opens.
	fileSearch            fileSearchCache
	projectEditor         *clientui.ProjectEditorDraft
	defRootSel            map[string]string
	defRootOpen           map[string]*bool
	projectEditorGen      uint64
	pendingToast          string
	prepareDraftGen       uint64
	panelFilesRoot        string
	workspaceBrowse       *clientcore.ServerDirectoryList
	workspaceBrowseTarget string
	workspaceBrowseGen    uint64
	workspaceSelectedPath string
	workspaceShowHidden   bool
	workspaceBrowseBusy   bool
	workspaceBrowseError  string

	// The folder list virtualizes directories past a few hundred entries,
	// and its chosen row indexes the entries it currently shows, -1 when
	// none of them is chosen (the opened folder is the choice instead). The
	// list and its choice are UI state, like the modal's flag.
	workspaceFolderList     ui.ListState
	workspaceFolderSelected int
	// workspaceListsReset asks the next browser build to start the list
	// afresh. It is set under mu and consumed by the UI thread.
	workspaceListsReset bool

	// workspaceDialog owns the add-project modal. Only the UI thread reads
	// or writes it: the modal binds it by pointer, so it stays outside mu.
	workspaceDialog bool

	// attachMu serializes the managed child's attach attempts: the bounded
	// wait under Start and the state watcher can both reach for a freshly
	// healthy child. managedAttached records, per fingerprint, the endpoint
	// the core's attachment was built on, so a spawned child that comes
	// back on a fresh ephemeral port is re-attached.
	attachMu        sync.Mutex
	managedAttached map[string]string

	started bool
	startMu sync.Mutex
}

// NewDesktop builds the shell without starting anything.
func NewDesktop(cfg DesktopConfig) (*Desktop, error) {
	clientui.UseZCodeTextRendering()
	if cfg.RegistryPath == "" || cfg.SaveStatePath == "" {
		registry, saveState, _, err := DefaultDesktopPaths()
		if err != nil {
			return nil, err
		}
		if cfg.RegistryPath == "" {
			cfg.RegistryPath = registry
		}
		if cfg.SaveStatePath == "" {
			cfg.SaveStatePath = saveState
		}
	}
	if cfg.Secrets == nil {
		if store, ok := clientcore.SecretsFileFromEnv(); ok {
			cfg.Secrets = store
		} else {
			cfg.Secrets = clientcore.NewFileTokenStore(filepath.Join(filepath.Dir(cfg.RegistryPath), desktopSecretsFileName))
		}
	}
	d := &Desktop{
		cfg:                     cfg,
		secretsStore:            cfg.Secrets,
		transcript:              newTranscript(),
		composer:                newComposer(),
		sidebarOpen:             true,
		paneTabsByWS:            map[string][]string{},
		paneActiveByWS:          map[string]int{},
		kanbanByWS:              map[string]*desktopKanbanState{},
		reviewBySession:         map[string]*reviewState{},
		reviewBusy:              map[string]bool{},
		workspaceFolderSelected: -1,
	}
	d.prefsPath = prefsPath(d.cfg.RegistryPath)
	d.prefs = loadPrefs(d.prefsPath)
	// The notification center's failures (a denied authorization, a bare
	// binary outside a bundle) are otherwise invisible in a bundled run,
	// whose stderr nobody sees; they land in a small log beside the prefs.
	d.notifyLogPath = filepath.Join(filepath.Dir(d.prefsPath), "logs", "notifications.log")
	_ = os.MkdirAll(filepath.Dir(d.notifyLogPath), 0o700)
	notifyLogPath = d.notifyLogPath
	d.terminalPercent = d.prefs.TerminalPercent
	d.terminalPercentShown = d.terminalPercent
	d.panePercent = d.prefs.PanePercent
	d.editorID = d.prefs.EditorID
	if d.editorID == "" {
		// The edit locks name their editor; the identity is opaque, random
		// once, and saved so a restart keeps it.
		d.editorID = "ed_" + randomToken()
		d.prefs.EditorID = d.editorID
		savePrefs(d.prefsPath, d.prefs)
	}
	registry, err := clientcore.OpenRegistry(d.cfg.RegistryPath)
	if err != nil {
		return nil, err
	}
	d.registry = registry
	sshKnownHosts, khErr := clientcore.OpenSSHKnownHosts(clientcore.SSHKnownHostsPathForRegistry(registry))
	if khErr != nil {
		return nil, khErr
	}
	d.sshKnownHosts = sshKnownHosts
	saveState, err := clientcore.OpenSaveState(d.cfg.SaveStatePath)
	if err != nil {
		return nil, err
	}
	d.saveState = saveState
	d.composerStorePath = filepath.Join(filepath.Dir(d.cfg.RegistryPath), composerStoreFile)
	d.composerStore = loadComposerStore(d.composerStorePath)
	d.core = clientcore.NewCore(clientcore.CoreConfig{})
	d.automations = clientui.NewAutomationsController(func() {
		if d.win != nil {
			go d.onMain(func() {})
		}
	})
	d.automations.SetCallbacks(d.openAutomationSession, d.closeAutomationsView)
	d.composer.actions = d.composerActions()
	d.composer.queueEditor = d.editorID
	return d, nil
}

// Core exposes the shell's client core.
func (d *Desktop) Core() *clientcore.Core { return d.core }

// Managed exposes the managed child's supervisor.
func (d *Desktop) Managed() *ManagedServer { return d.managed }

// themeFor is the theme a view builds with: the app's own palette for the
// appearance, following the system when the user chose System, and carrying
// the desktop's text scale, contrast, and motion preferences.
func (d *Desktop) themeFor(c *ui.Context) *ui.Theme {
	dark := c.Theme().Dark
	d.mu.Lock()
	appearance := d.prefs.Appearance
	d.mu.Unlock()
	switch appearance {
	case appearanceLight:
		dark = false
	case appearanceDark:
		dark = true
	}
	prefs := c.Preferences()
	// The neutral brand owns primary actions, links, and focus rings; the
	// desktop's accent color must not recolor them.
	prefs.Accent = ui.Color{}
	return clientui.ThemeFor(dark).WithPreferences(prefs)
}

// setAppearance records the appearance choice and re-themes the windows.
// The preference file's write runs off the calling thread: a view callback
// never waits on the file system.
func (d *Desktop) setAppearance(value string) {
	d.mu.Lock()
	d.prefs.Appearance = value
	prefs := d.prefs
	d.mu.Unlock()
	go savePrefs(d.prefsPath, prefs)
}

// setNotifications records whether attention intents post notifications.
// The preference file's write runs off the calling thread.
func (d *Desktop) setNotifications(on bool) {
	d.mu.Lock()
	d.prefs.Notifications = on
	prefs := d.prefs
	d.mu.Unlock()
	go savePrefs(d.prefsPath, prefs)
}

// Start brings the shell's data plane up: the managed child (when
// configured) and, once it or an existing instance is healthy, the core
// attachment over loopback with the local token and the discovered pin.
// The servers the user added — remote or manually started local ones —
// attach from the registry, and the app reopens where the user was. A
// managed child that never comes up is a display state, not a dead start:
// the registry and the navigation still come up, and the watcher attaches
// the child whenever the supervision reports it healthy.
func (d *Desktop) Start(ctx context.Context) error {
	d.startMu.Lock()
	if d.started {
		d.startMu.Unlock()
		return nil
	}
	d.started = true
	d.startMu.Unlock()

	if d.cfg.Managed.Binary != "" {
		d.managed = NewManagedServer(d.cfg.Managed)
		if err := d.managed.Start(ctx); err != nil {
			return err
		}
		// The spawn path returns before the child is up; wait — bounded —
		// for its first healthy report and attach then.
		if err := d.attachManagedWhenReady(ctx); err != nil {
			log.Printf("ui: attach the managed server: %v", err)
		}
		go d.watchManaged()
	}
	d.attachRegistry()
	d.restoreNavigation()
	return nil
}

// managedStartWait bounds the shell's wait for the spawned child's first
// healthy report. The supervisor's own spawn wait bounds one child; a child
// that records its first crash leaves Starting at once, ending the wait
// early. The margin covers the wait's probe and bookkeeping.
const managedStartWait = defaultSpawnWait + 5*time.Second

// attachManagedWhenReady attaches the managed child, waiting out a spawn
// that has not reported yet: ManagedServer.Start returns as soon as the
// supervision is on its way — with a healthy instance it found, or with a
// spawn still coming up — so the shell waits for the first healthy report
// before wiring the child into the core. The wait ends when the child
// reports, when the supervision leaves Starting (a first crash, a give-up,
// a stop), or when the bound passes. Whatever the outcome, Start's
// remaining work — the registry and the user's place — still runs, and the
// watcher attaches a child that turns healthy later.
func (d *Desktop) attachManagedWhenReady(ctx context.Context) error {
	if d.managedHealthy() {
		_, err := d.attachManaged()
		return err
	}
	signals, cancel := d.managed.Subscribe()
	defer cancel()
	deadline := time.Now().Add(managedStartWait)
	for {
		if d.managedHealthy() {
			_, err := d.attachManaged()
			return err
		}
		if state := d.managed.State(); state != ManagedStarting {
			return fmt.Errorf("ui: the managed server is %s: %v", state, d.managed.Err())
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errors.New("ui: the managed server did not report an endpoint in time")
		}
		select {
		case <-signals:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(remaining):
		}
	}
}

// managedHealthy reports whether the supervised child has an identity the
// shell can attach to: the endpoint and fingerprint the discovery file
// named, copied by the supervisor while the child is up.
func (d *Desktop) managedHealthy() bool {
	return d.managed.Endpoint() != "" && d.managed.Fingerprint() != ""
}

// watchManaged keeps the core's managed attachment in step with the
// supervision, the way subscribe() keeps the view in step with it: a child
// that turns healthy after the Start wait gave up is attached here, and a
// spawned child that crashed and came back on a fresh ephemeral port is
// re-attached — the pinned fingerprint is the server's identity, the
// endpoint is not (GLOSSARY: managed server). It runs until the app quits,
// like the core's own repaint loop.
func (d *Desktop) watchManaged() {
	signals, cancel := d.managed.Subscribe()
	defer cancel()
	for range signals {
		d.syncManagedAttachment()
	}
}

// syncManagedAttachment is one watcher pass over the supervision state.
func (d *Desktop) syncManagedAttachment() {
	d.attachMu.Lock()
	defer d.attachMu.Unlock()
	endpoint := d.managed.Endpoint()
	fingerprint := d.managed.Fingerprint()
	if endpoint == "" || fingerprint == "" {
		return // starting, restarting, failed, stopped: nothing to attach to
	}
	if _, err := d.core.Server(fingerprint); err != nil {
		// Never attached: the Start wait gave up on a child that was still
		// crashing, and this one is up now.
		if _, err := d.attachManagedLocked(); err != nil {
			log.Printf("ui: attach the managed server: %v", err)
		}
		return
	}
	if d.managedAttached[fingerprint] == endpoint {
		return
	}
	// A spawned child came back on a fresh ephemeral port: re-attach on the
	// new endpoint, and put the user back where they were — the open
	// session's projection dropped with the old attachment.
	d.core.Detach(fingerprint)
	delete(d.managedAttached, fingerprint)
	fresh, err := d.attachManagedLocked()
	if err != nil {
		log.Printf("ui: re-attach the managed server: %v", err)
		return
	}
	d.mu.Lock()
	session := d.activeSessionID
	d.mu.Unlock()
	if session != "" {
		_ = fresh.SetFocus(clientcore.IDs(clientcore.ParseID(session)))
	}
}

// attachManaged wires the healthy managed child, or the instance this
// launch attached to, into the core: pinned TLS from the discovery
// fingerprint, the state directory's local token, and the managed link.
// The server's stable identity is its certificate fingerprint, so the
// registry entry keeps its key when the endpoint changes.
func (d *Desktop) attachManaged() (*clientcore.ServerCore, error) {
	d.attachMu.Lock()
	defer d.attachMu.Unlock()
	return d.attachManagedLocked()
}

// attachManagedLocked is attachManaged with the attach attempts
// serialized: it runs with attachMu held. It is a no-op on a child already
// attached on the same endpoint, whether by the Start wait or the watcher.
func (d *Desktop) attachManagedLocked() (*clientcore.ServerCore, error) {
	endpoint := d.managed.Endpoint()
	fingerprint := d.managed.Fingerprint()
	if endpoint == "" || fingerprint == "" {
		return nil, errors.New("ui: the managed server did not report its endpoint")
	}
	d.mu.Lock()
	quitting := d.quitting
	d.mu.Unlock()
	if quitting {
		return nil, errors.New("ui: the desktop is quitting")
	}
	if _, err := d.core.Server(fingerprint); err == nil {
		// Attached already, on the endpoint the attachment was built for.
		return nil, nil
	}
	pin, err := clientcore.ParsePin(fingerprint)
	if err != nil {
		return nil, err
	}
	token, err := d.managedToken()
	if err != nil {
		return nil, err
	}
	server, err := d.core.Attach(fingerprint, clientkit.ConnectionConfig{
		Endpoint:  endpoint,
		Pin:       pin,
		Tokens:    clientcore.StaticTokenSource(token),
		Link:      clientcore.LinkManaged,
		UserAgent: "artemis-desktop/" + version.Version,
	})
	if err != nil {
		return nil, fmt.Errorf("ui: attach the managed server: %w", err)
	}
	if err := server.Connection().Connect(); err != nil {
		return nil, err
	}
	if d.managedAttached == nil {
		d.managedAttached = map[string]string{}
	}
	d.managedAttached[fingerprint] = endpoint
	d.mu.Lock()
	if d.serverNames == nil {
		d.serverNames = map[string]string{}
	}
	d.serverNames[fingerprint] = msgNow("settings.servers.managed", nil)
	// The managed server is where the user was, until anything else is:
	// the saved navigation restores over it when it names another server.
	nothingActive := d.activeServerID == ""
	if nothingActive {
		d.activeServerID = fingerprint
	}
	d.mu.Unlock()
	if nothingActive {
		state := d.saveState.State()
		state.Server = fingerprint
		_ = d.saveState.Set(state)
	}
	// A fresh attach is the model catalog's retry seam: a child that came
	// up after the startup fetch found no active server — or whose first
	// fetch failed — gets its models fetched here, once per server. This
	// point is reached only on a fresh attach; an attached child returns
	// earlier.
	d.refreshModels()
	return server, nil
}

// managedToken reads the managed child's local token. The token is never
// logged or persisted by the shell.
func (d *Desktop) managedToken() (string, error) {
	if d.cfg.TokenForManaged != nil {
		return d.cfg.TokenForManaged()
	}
	data, err := os.ReadFile(filepath.Join(d.cfg.Managed.StateDir, auth.LocalTokenFile))
	if err != nil {
		return "", fmt.Errorf("ui: read the managed server's local token: %w", err)
	}
	token := string(data)
	if token == "" {
		return "", errors.New("ui: the managed server's local token file is empty")
	}
	return token, nil
}

// desktopSecretsFileName names the desktop's private token file beside
// registry.json: one 0600 JSON object keyed by TokenStore key (device token
// under serverID, relay ticket under serverID+clientcore.RelaySecretSuffix,
// enrollment key under clientcore.SSHRelayEnrollStoreKey). The desktop never
// touches mygo.Secrets or migrates items out of the OS keychain: on macOS a
// login-keychain item without keychain-access-groups entitlements binds its
// ACL partition to the binary's cdhash, so every rebuild or signature change
// re-prompts per item even with a persistent self-signed certificate
// (ADR-0029).
const desktopSecretsFileName = "secrets.json"

// secrets returns the shell's one shared token store: the injected store,
// or the private 0600 file store built once in NewDesktop.
func (d *Desktop) secrets() clientcore.TokenStore {
	return d.secretsStore
}

// attachRegistry attaches every server the registry carries — a remote
// server or a manually started local one the user added, each over its
// pinned direct link with its device token. A server that fails to attach
// stays in the registry; its connection's own state machine reports the
// reason in the rail.
func (d *Desktop) attachRegistry() {
	for _, entry := range d.registry.Servers() {
		if _, err := d.core.Server(entry.ID); err == nil {
			continue // already attached this launch
		}
		if _, err := d.attachEntry(entry); err != nil {
			log.Printf("ui: attach %s: %v", entry.Name, err)
			continue
		}
		d.setServerName(entry.ID, entry.Name)
	}
}

// attachEntry wires one registry entry into the core: pinned TLS, the
// entry's device token from the secret store, and the link kind it was
// paired with. A relay-linked server rides the relay transport with the
// relay ticket from its own secret slot; the link kind is what pairing
// fixed, and there is no way to change it short of re-pairing.
func (d *Desktop) attachEntry(entry clientcore.ServerEntry) (*clientcore.ServerCore, error) {
	pin, err := clientcore.ParsePin(entry.Pin)
	if err != nil {
		return nil, err
	}
	cfg := clientkit.ConnectionConfig{
		Endpoint:  entry.Endpoint,
		Pin:       pin,
		Tokens:    clientcore.TokenSourceFor(d.secrets(), entry.ID),
		Link:      entry.Link,
		UserAgent: "artemis-desktop/" + version.Version,
	}
	if entry.Link == clientcore.LinkRelay {
		if entry.RelayID == "" {
			return nil, errors.New("ui: the relay-linked server carries no relay id")
		}
		transport, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
			URL:     entry.Endpoint,
			RelayID: entry.RelayID,
			Tickets: clientcore.RelayTicketSourceFor(d.secrets(), entry.ID),
			Pin:     pin,
		})
		if err != nil {
			return nil, fmt.Errorf("ui: build the relay transport: %w", err)
		}
		base, err := clientcore.RelayConnectionBase(entry.Endpoint)
		if err != nil {
			return nil, err
		}
		cfg.Transport = transport
		// The transport ignores the host; the base keeps every request path
		// well-formed.
		cfg.Endpoint = base
	}
	server, err := d.core.AttachDevice(entry.ID, cfg, deviceIdentityFor(entry, clientkit.KindDesktop))
	if err != nil {
		return nil, err
	}
	if err := server.Connection().Connect(); err != nil {
		d.core.Detach(entry.ID)
		return nil, err
	}
	return server, nil
}

// deviceIdentityFor pairs a registry entry with the device the pairing
// enrolled: the client reports its own facts on every live connection. An
// entry that carries no device ID — a manual add, the managed child —
// reports nothing.
func deviceIdentityFor(entry clientcore.ServerEntry, kind string) clientcore.DeviceIdentity {
	if entry.DeviceID == "" {
		return clientcore.DeviceIdentity{}
	}
	return clientcore.DeviceIdentity{
		ID:   string(entry.DeviceID),
		Info: func() clientkit.DeviceInfo { return clientkit.LocalDeviceInfo(kind) },
	}
}

// AddServerSpec is one server the user adds: a named link to an endpoint,
// pinned to its certificate fingerprint, authorized by a device token. A
// direct link names the server's own endpoint; a relay link names the
// relay's public URL with the relay ID naming the server at it, and its
// long-lived relay ticket rides to the secret store beside the token.
type AddServerSpec struct {
	// Name is the user-visible label.
	Name string
	// Endpoint is the base URL the link kind connects to: the server's
	// HTTPS base for a direct link, the relay's ws:// or wss:// URL for a
	// relay link.
	Endpoint string
	// Pin is the canonical `sha256:…` certificate fingerprint. The
	// connection refuses a direct link without one.
	Pin string
	// Token is the device token the server issued the client.
	Token string
	// DeviceID is the device the pairing enrolled on the server, whose
	// facts the client reports on every live connection. Empty pairs no
	// device.
	DeviceID string
	// Link is the connection path the pairing fixed. Empty pairs direct.
	Link clientcore.ServerLinkKind
	// RelayID names the server at the relay, required for a relay link.
	RelayID string
	// RelayTicket is the long-lived relay credential a relay pairing
	// minted, stored beside the device token.
	RelayTicket string
}

// AddServer adds a server to the registry and attaches to it. The entry's
// stable ID is the pin: the server's identity, kept when the endpoint
// changes. Adding an attached server again replaces its entry and
// reattaches it.
func (d *Desktop) AddServer(spec AddServerSpec) (string, error) {
	if spec.Token == "" {
		return "", errors.New("ui: a device token is required")
	}
	if _, err := clientcore.ParsePin(spec.Pin); err != nil {
		return "", fmt.Errorf("ui: %w", err)
	}
	link := spec.Link
	if link == "" {
		link = clientcore.LinkDirect
	}
	// ParsePin is strict about the canonical form, so the pin is the
	// canonical fingerprint the registry keys on.
	fingerprint := spec.Pin
	entry := clientcore.ServerEntry{
		ID:       fingerprint,
		Name:     spec.Name,
		Endpoint: spec.Endpoint,
		Pin:      fingerprint,
		DeviceID: clientcore.ParseDeviceID(spec.DeviceID),
		Link:     link,
		RelayID:  spec.RelayID,
	}
	if err := d.registry.Put(entry); err != nil {
		return "", err
	}
	if err := d.secrets().Put(fingerprint, spec.Token); err != nil {
		return "", fmt.Errorf("ui: store the device token: %w", err)
	}
	if spec.RelayTicket != "" {
		if err := clientcore.StoreRelayTicket(d.secrets(), fingerprint, spec.RelayTicket); err != nil {
			return "", fmt.Errorf("ui: store the relay ticket: %w", err)
		}
	}
	if _, err := d.core.Server(fingerprint); err == nil {
		d.core.Detach(fingerprint)
	}
	if _, err := d.attachEntry(entry); err != nil {
		return "", err
	}
	d.setServerName(fingerprint, spec.Name)
	return fingerprint, nil
}

// RenameServer renames one registry entry: the stable ID stays, the display
// name changes everywhere the shell shows it. The device's own name on the
// server is the device list's business, not the entry's.
func (d *Desktop) RenameServer(serverID, name string) error {
	entry, ok := d.registry.Get(serverID)
	if !ok {
		return fmt.Errorf("ui: unknown server %s", shortID(serverID))
	}
	entry.Name = name
	if err := d.registry.Put(entry); err != nil {
		return err
	}
	d.setServerName(serverID, name)
	return nil
}

// RemoveServer removes one registry entry: the device leaves the server
// while its token still works, then the attach drops, the entry goes, and
// its device token and relay ticket go with it. The shell moves off the
// server when it was the one showing. The blocking work — the revoke, the
// connection stop, the registry file write, the token store —
// runs off the main thread; a UI callback never waits on it. The revoke is
// best effort: an unreachable server keeps its enrollment, and the local
// entry still goes.
func (d *Desktop) RemoveServer(serverID string) {
	go func() {
		revokeErr := d.revokeOwnDevice(serverID)
		d.core.Detach(serverID)
		removeErr := d.registry.Remove(serverID)
		secretErr := d.secrets().Delete(serverID)
		ticketErr := clientcore.DeleteRelayTicket(d.secrets(), serverID)
		if revokeErr != nil || removeErr != nil || secretErr != nil || ticketErr != nil {
			log.Printf("ui: remove the server %s: %v / %v / %v / %v",
				shortID(serverID), revokeErr, removeErr, secretErr, ticketErr)
		}
		d.onMain(func() { d.finishRemoveServer(serverID) })
	}()
}

// revokeOwnDevice revokes the device this client paired with on one server,
// before the attach drops. A server that was never paired, or one that is
// unreachable, is left as it is.
func (d *Desktop) revokeOwnDevice(serverID string) error {
	entry, ok := d.registry.Get(serverID)
	if !ok || entry.DeviceID == "" {
		return nil
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		return nil // not attached: nothing to revoke through
	}
	if server.State() != clientkit.StateLive && server.State() != clientkit.StateDegraded {
		return nil // unreachable: the local entry still goes
	}
	return server.Connection().RevokeDevice(context.Background(), string(entry.DeviceID))
}

// finishRemoveServer is the removal's UI half. It runs on the main thread,
// and nothing in it waits on the file system: the navigation's save-state
// write goes to a worker like every other write in this path.
func (d *Desktop) finishRemoveServer(serverID string) {
	d.mu.Lock()
	removingActive := d.activeServerID == serverID
	if removingActive {
		d.activeServerID = ""
		d.activeSessionID = ""
	}
	d.mu.Unlock()
	if removingActive {
		d.draftWorkspace = ""
		d.drafts = nil
		d.titleHints = nil
	}
	d.composer.Reset()
	d.composerScope = ""
	d.transcript = newTranscript()
	d.clearSheet()
	d.clearPanel()
	d.clearTerminals()
	d.saveNavigationAsync()
}

// restoreNavigation reopens where the user was: the saved server and
// session — navigation only, never conversation.
func (d *Desktop) restoreNavigation() {
	state := d.saveState.State()
	if state.Server == "" {
		return
	}
	server, err := d.core.Server(state.Server)
	if err != nil {
		return
	}
	d.mu.Lock()
	d.activeServerID = state.Server
	if state.Session != "" {
		d.activeSessionID = string(state.Session)
		d.restoredSessionID = string(state.Session)
	}
	session := d.activeSessionID
	d.mu.Unlock()
	if session != "" {
		_ = server.SetFocus(clientcore.IDs(clientcore.ParseID(session)))
	}
}

// composerActions wires the composer to the shell's calls.
func (d *Desktop) composerActions() ComposerActions {
	return ComposerActions{
		Send:                  d.sendPrompt,
		Stop:                  d.interrupt,
		Attach:                d.attachFiles,
		Commands:              d.commandsSource,
		ActionCommands:        d.slashActions,
		Skills:                d.skillsSource,
		Models:                d.modelsSource,
		ApplyModel:            d.applyModel,
		Model:                 d.liveModel,
		CanSend:               d.canSend,
		History:               d.composerHistory,
		CommandsLoading:       d.commandsLoading,
		SkillsLoading:         d.skillsLoading,
		Paste:                 d.pasteInto,
		PasteText:             d.clipboardText,
		OpenAttachment:        d.openComposerAttachment,
		ContextUsage:          d.contextUsage,
		ProviderTitle:         d.providerTitle,
		Project:               d.composerProject,
		Projects:              d.composerProjects,
		SelectProject:         d.prepareProjectDraft,
		AddProject:            d.quickAddWorkspace,
		EditProject:           d.editDraftProject,
		Files:                 d.composerFiles,
		FilesLoading:          d.composerFilesLoading,
		SearchFiles:           d.searchComposerFiles,
		WorktreeDraft:         d.worktreeDraftOptionsForComposer,
		PromptSuggestionState: d.promptSuggestionState,
		PromptSuggestionStart: d.startPromptSuggestion,
		Activity: clientui.ActivityActions{
			OnCancelJob:      d.cancelActivityJob,
			OnOpenJob:        d.openActivityJob,
			OnCancelSubagent: d.cancelActivitySubagent,
			OnOpenSubagent:   d.openActivitySubagent,
		},
		Queue: QueuePanel{
			Items:      d.queueEntries,
			Paused:     d.queuePaused,
			Withdraw:   d.queueWithdraw,
			RunNow:     d.queueRunNow,
			Reorder:    d.queueReorder,
			Resume:     d.queueResume,
			BeginEdit:  d.queueBeginEdit,
			SubmitEdit: d.queueSubmitEdit,
			CancelEdit: d.queueReleaseEdit,
			EditHeld:   d.queueEditHeld,
		},
	}
}

// commandsLoading reports whether the focused workspace's command fetch is
// in flight, so the slash panel shows its loading row. An injected command
// source is never loading.
func (d *Desktop) commandsLoading() bool {
	workspace := ""
	if d.draftWorkspace != "" {
		workspace = d.draftWorkspace
	} else if _, proj, ok := d.activeSession(); ok {
		workspace = string(proj.Session.WorkspaceID)
	}
	if workspace == "" || d.cfg.Commands != nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.commandsTried[workspace] && d.commands[workspace] == nil
}

// skillsLoading reports whether the focused workspace's skill fetch is in
// flight, as commandsLoading does for commands.
func (d *Desktop) skillsLoading() bool {
	workspace := ""
	if d.draftWorkspace != "" {
		workspace = d.draftWorkspace
	} else if _, proj, ok := d.activeSession(); ok {
		workspace = string(proj.Session.WorkspaceID)
	}
	if workspace == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.skillsTried[workspace] && d.skills[workspace] == nil
}

// contextUsage reads the open session's context usage: the last reported
// turn's input plus its output — the context the next request carries —
// over the model's window. The window is the session's own selection when
// it has one, and the model the turn actually ran on otherwise: a session
// without a selection falls through at turn time, and its choice rides the
// usage report.
func (d *Desktop) contextUsage() clientui.ContextUsageInfo {
	info := clientui.ContextUsageInfo{}
	_, proj, ok := d.activeSession()
	if !ok {
		return info
	}
	usage, ok := clientcore.LastTurnUsage(proj.Messages)
	if !ok {
		return info
	}
	info.Last = &clientui.UsageSnapshot{
		Input:      usage.Input,
		Output:     usage.Output,
		Reasoning:  usage.Reasoning,
		CacheRead:  usage.CacheRead,
		CacheWrite: usage.CacheWrite,
	}
	info.Used = usage.Input + usage.Output
	info.Limit = d.currentModelContext()
	if info.Limit <= 0 {
		info.Limit = d.modelContextOf(usage.ProviderID, usage.ModelID)
	}
	return info
}

// currentModelContext is the open model's context window, 0 when the
// catalog lacks the model or its limits.
func (d *Desktop) currentModelContext() int64 {
	reference := d.liveModel()
	base, _ := clientcore.SplitModelReference(reference)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, model := range d.models {
		if model.Reference == base {
			return model.Context
		}
	}
	return 0
}

// modelContextOf is the context window the catalog reports for a turn's
// provider/model pair — the selection a session without its own resolves
// at turn time — 0 when the catalog lacks the pair.
func (d *Desktop) modelContextOf(providerID, modelID string) int64 {
	if providerID == "" || modelID == "" {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, model := range d.models {
		if model.ProviderID != providerID {
			continue
		}
		// The reference is provider/model#variant; the pair matches the
		// model's segment exactly, variant aside.
		base := model.Reference
		if i := strings.IndexByte(base, '#'); i >= 0 {
			base = base[:i]
		}
		if base == providerID+"/"+modelID {
			return model.Context
		}
	}
	return 0
}

// providerTitle is one provider's display name: the settings page's rows
// when they arrived, the raw ID otherwise.
func (d *Desktop) providerTitle(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, row := range d.providers {
		if row.id == id {
			return row.name
		}
	}
	return id
}

// composerProject reports the open draft's project for the composer chip.
// A loose task is not bound to a project, so it shows no project chip.
func (d *Desktop) composerProject() (id, name string, ok bool) {
	if d.draftWorkspace == "" || clientcore.IsLooseWorkspace(clientcore.ParseID(d.draftWorkspace)) {
		return "", "", false
	}
	name = d.draftWorkspace
	if server, _, ok := d.activeServer(); ok {
		for _, item := range server.Workspaces() {
			if string(item.ID) == d.draftWorkspace {
				name = item.Name
				break
			}
		}
	}
	return d.draftWorkspace, name, true
}

// composerProjects lists the project chip's switch targets.
func (d *Desktop) composerProjects() []ProjectOption {
	server, _, ok := d.activeServer()
	if !ok {
		return nil
	}
	workspaces := server.Workspaces()
	projects := make([]ProjectOption, 0, len(workspaces))
	for _, item := range workspaces {
		projects = append(projects, ProjectOption{ID: string(item.ID), Name: item.Name, MultiRoot: len(item.Roots) > 1})
	}
	return projects
}

// commandsSource is the slash menu's entries: the injected source, or the
// focused session's workspace commands fetched over the server's commands
// endpoint — the same catalog a prompt's `/<command ID>` expands through.
func (d *Desktop) commandsSource() []SlashCommand {
	if d.cfg.Commands != nil {
		return d.cfg.Commands()
	}
	if d.draftWorkspace != "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.commands[d.draftWorkspace]
	}
	_, proj, ok := d.activeSession()
	if !ok {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.commands[string(proj.Session.WorkspaceID)]
}

// skillsSource is the slash panel's skills section: the focused
// workspace's skills fetched over the server's skills endpoint — the same
// catalog the skill tool activates through.
func (d *Desktop) skillsSource() []SkillOption {
	if d.draftWorkspace != "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.skills[d.draftWorkspace]
	}
	_, proj, ok := d.activeSession()
	if !ok {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.skills[string(proj.Session.WorkspaceID)]
}

// refreshSkills fetches one workspace's skills for the slash panel, once
// per workspace under the commands' discipline: the tried mark goes on
// before the fetch leaves, and an unreachable listing takes the mark back
// off, so a later session switch retries the workspace.
func (d *Desktop) refreshSkills(workspace clientcore.ID) {
	if workspace == "" {
		return
	}
	d.mu.Lock()
	tried := d.skillsTried[string(workspace)]
	serverID := d.activeServerID
	if !tried {
		if d.skillsTried == nil {
			d.skillsTried = map[string]bool{}
		}
		d.skillsTried[string(workspace)] = true
	}
	d.mu.Unlock()
	if tried {
		return
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		d.mu.Lock()
		delete(d.skillsTried, string(workspace))
		d.mu.Unlock()
		return
	}
	go func() {
		list, err := server.Connection().ListSkills(context.Background(), workspace)
		if err != nil {
			d.onMain(func() {
				d.mu.Lock()
				delete(d.skillsTried, string(workspace))
				d.mu.Unlock()
			})
			return
		}
		options := make([]SkillOption, 0, len(list.Items))
		for _, item := range list.Items {
			title := item.ID
			if item.Name.Set && item.Name.Value != "" {
				title = item.Name.Value
			}
			options = append(options, SkillOption{
				ID:          item.ID,
				Title:       title,
				Description: item.Description.Or(""),
			})
		}
		d.onMain(func() {
			d.mu.Lock()
			if d.skills == nil {
				d.skills = map[string][]SkillOption{}
			}
			d.skills[string(workspace)] = options
			d.mu.Unlock()
		})
	}()
}

// invalidateSlashCatalog drops one workspace's cached slash commands and
// skills and refetches them, so Settings edits and /reload show up in an
// already-focused composer without restarting the app.
func (d *Desktop) invalidateSlashCatalog(workspace string) {
	if workspace == "" {
		return
	}
	d.mu.Lock()
	if d.commandsTried != nil {
		delete(d.commandsTried, workspace)
	}
	if d.commands != nil {
		delete(d.commands, workspace)
	}
	if d.skillsTried != nil {
		delete(d.skillsTried, workspace)
	}
	if d.skills != nil {
		delete(d.skills, workspace)
	}
	d.mu.Unlock()
	id := clientcore.ParseID(workspace)
	d.refreshCommands(id)
	d.refreshSkills(id)
}

// refreshCommands fetches one workspace's commands for the slash menu, once
// per workspace: the tried mark goes on before the fetch leaves, so a view
// rebuild while the fetch is in flight does not start a second one. An
// unreachable listing takes the mark back off, so a later session switch
// retries the workspace; the menu itself stays closed for a workspace whose
// fetch has not landed.
func (d *Desktop) refreshCommands(workspace clientcore.ID) {
	if d.cfg.Commands != nil || workspace == "" {
		return
	}
	d.mu.Lock()
	tried := d.commandsTried[string(workspace)]
	serverID := d.activeServerID
	if !tried {
		if d.commandsTried == nil {
			d.commandsTried = map[string]bool{}
		}
		d.commandsTried[string(workspace)] = true
	}
	d.mu.Unlock()
	if tried {
		return
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		d.mu.Lock()
		delete(d.commandsTried, string(workspace))
		d.mu.Unlock()
		return
	}
	go func() {
		list, err := server.Connection().ListCommands(context.Background(), workspace)
		if err != nil {
			d.onMain(func() {
				d.mu.Lock()
				delete(d.commandsTried, string(workspace))
				d.mu.Unlock()
			})
			return
		}
		options := make([]SlashCommand, 0, len(list.Items))
		for _, item := range list.Items {
			options = append(options, SlashCommand{
				ID:          item.ID,
				Title:       item.ID,
				Description: item.Description.Or(""),
			})
		}
		d.onMain(func() {
			d.mu.Lock()
			if d.commands == nil {
				d.commands = map[string][]SlashCommand{}
			}
			d.commands[string(workspace)] = options
			d.mu.Unlock()
		})
	}()
}

// modelsSource is the model picker's catalog: the injected source, or the
// list the shell fetched from the server.
func (d *Desktop) modelsSource() []ModelOption {
	if d.cfg.Models != nil {
		return d.cfg.Models()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.models
}

// liveAgent is the profile whose default model pair previews in the
// composer: the open session's agent, or Build for a draft. The agent itself
// is never shown in the composer.
func (d *Desktop) liveAgent() string {
	if d.draftWorkspace != "" {
		return clientui.ResolveAgentSelection("")
	}
	_, proj, ok := d.activeSession()
	if !ok {
		return clientui.ResolveAgentSelection("")
	}
	if agent, ok := proj.Session.AgentID.Get(); ok && agent != "" {
		return agent
	}
	return clientui.ResolveAgentSelection("")
}

// liveModel is the model+thought-level pair the picker names, equal to what
// the server will run: an open session's non-empty session.model; a draft's
// own pick else the project's last manual pair; otherwise the server's
// authoritative resolution (shared turn resolution core), cached briefly by
// config revision and model catalog generation while a fetch runs off-thread.
func (d *Desktop) liveModel() string {
	in := clientui.LiveModelInput{
		AgentDefault:  d.agentModelOf(d.liveAgent()),
		ConfigDefault: d.configDefaultModel,
		Models:        d.modelsSource(),
	}
	var server *clientcore.ServerCore
	var workspaceID, sessionID, draftAgent string
	if d.draftWorkspace != "" {
		in.Draft = true
		if draft := d.currentDraft(); draft != nil {
			in.DraftModel = draft.model
		}
		draftAgent = d.liveAgent()
		if srv, _, ok := d.activeServer(); ok {
			server = srv
			workspaceID = d.draftWorkspace
			in.WorkspaceLast = clientcore.WorkspaceLastModel(srv.Workspaces(), workspaceID)
		}
	} else if srv, proj, ok := d.activeSession(); ok {
		server = srv
		in.SessionModel = proj.Session.Model.Or("")
		workspaceID = string(proj.Session.WorkspaceID)
		sessionID = string(proj.Session.ID)
	}
	needsServerDefault := (!in.Draft && in.SessionModel == "") ||
		(in.Draft && in.DraftModel == "" && in.WorkspaceLast == "")
	if needsServerDefault && server != nil && workspaceID != "" {
		d.mu.Lock()
		gen := d.modelsGeneration
		d.mu.Unlock()
		key := fmt.Sprintf("%s|%s|%s|%s|%d", workspaceID, sessionID, draftAgent, server.ConfigRevision(), gen)
		if d.resolvedModels.Begin(key, time.Now()) {
			go func() {
				model, err := server.Connection().ResolvedModel(context.Background(), workspaceID, sessionID, draftAgent)
				d.onMain(func() { d.resolvedModels.Complete(key, model, err == nil, time.Now()) })
			}()
		}
		if value, ok := d.resolvedModels.Lookup(key); ok {
			in.ResolvedDefault, in.ResolvedDefaultReady = value, true
		}
	}
	return clientui.ResolveLiveModel(in)
}

// canSend reports whether a send has somewhere to go.
func (d *Desktop) canSend() bool {
	if _, _, ok := d.activeSession(); ok {
		return true
	}
	return d.draftWorkspace != ""
}

// wireComposerSources feeds the composer's model picker with the server's
// merged catalog over GET /api/v1/models and loads the configured defaults.
// It runs once the attachment is live.
func (d *Desktop) wireComposerSources() {
	d.refreshModels()
	d.refreshConfigValues()
}

// refreshConfigValues fetches the active server's redacted config values the
// composer's defaults and the Agents page's defaults card resolve through: on
// attach, after a config patch or /reload changes them, and when the feed
// reports a revision newer than the one applied. A failed fetch leaves the
// values as they were; the chains then skip a missing rung. An absent value
// clears its rung — the resolution omits an unset model. The values are
// UI-thread state, written and read on the main goroutine.
//
// One read is out at a time, so no answer lands over a newer one: a call
// during a read is owed one follow-up instead. An answer stamps the revision
// it was read at, which is what the defaults card compares the feed's
// against; a failed read stamps the revision it attempted, so the card does
// not retry it every frame. A read that left with a defaults write still out
// only stamps: it may predate the write, whose completion orders the read
// that applies.
func (d *Desktop) refreshConfigValues() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	attempted := server.ConfigRevision()
	d.mu.Lock()
	if d.configDefaultsFetching {
		d.configDefaultsDirty = true
		d.mu.Unlock()
		return
	}
	d.configDefaultsFetching = true
	d.configDefaultsFetchedStamp = server.ConfigStamp()
	settled := d.configDefaultSettled
	d.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			d.configDefaultsFetching = false
			if err != nil {
				d.configDefaultsRevision = attempted
			} else {
				d.configDefaultsRevision = revision.Revision
				if d.configDefaultWrites == settled {
					d.configDefaultModel = ""
					if raw, ok := revision.Values["model"]; ok {
						_ = json.Unmarshal(raw, &d.configDefaultModel)
					}
					promptPrediction := true
					if raw, ok := revision.Values["promptPrediction"]; ok {
						_ = json.Unmarshal(raw, &promptPrediction)
					}
					d.configPromptPrediction = &promptPrediction
					if raw, ok := revision.Values["agents"]; ok {
						var agents any
						if err := json.Unmarshal(raw, &agents); err == nil {
							d.configAgents = configAgentModels(agents)
						}
					}
				}
			}
			dirty := d.configDefaultsDirty
			d.configDefaultsDirty = false
			d.mu.Unlock()
			if dirty {
				d.refreshConfigValues()
			}
		})
	}()
}

// configAgentModels reads each agent's configured model + thought-level pair
// out of the redacted agents map as one `provider/model[#level]` reference:
// an entry that is not an object, or names no model, contributes nothing, and
// a thought level without a model is never emitted on its own.
func configAgentModels(raw any) map[string]string {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(object))
	for id, entry := range object {
		fields, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if model, ok := fields["model"].(string); ok && model != "" {
			thought, _ := fields["thoughtLevel"].(string)
			out[id] = clientui.PairModelReference(model, thought)
		}
	}
	return out
}

// agentModelOf is one agent profile's configured model.
func (d *Desktop) agentModelOf(agent string) string {
	return d.configAgents[agent]
}

// refreshModels fetches the active server's merged model catalog for the
// composer's picker, for the workspace the composer drafts for: the open
// session's, else the draft's, else the global listing. The tried mark goes
// on before the fetch leaves, so a re-entry while the fetch is in flight
// does not start a second one; a failed fetch takes the mark back off, so
// the next attach retries the server — the catalog of a server that
// attached after the startup fetch gave up, or whose first fetch failed,
// still reaches the picker without a restart. An absent active server stays
// unmarked: nothing was attempted.
func (d *Desktop) refreshModels() {
	if d.cfg.Models != nil {
		return
	}
	server, serverID, ok := d.activeServer()
	if !ok {
		return
	}
	workspace := d.composerWorkspace()
	d.mu.Lock()
	tried := d.modelsTried[serverID]
	if !tried {
		if d.modelsTried == nil {
			d.modelsTried = map[string]bool{}
		}
		d.modelsTried[serverID] = true
		d.modelsWorkspace = workspace
	}
	d.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().Models(context.Background(), clientcore.ParseID(workspace), true)
		if err != nil {
			// An unreachable catalog takes its try back: the next attach
			// retries the server.
			d.onMain(func() {
				d.mu.Lock()
				delete(d.modelsTried, serverID)
				d.mu.Unlock()
			})
			return
		}
		options := make([]ModelOption, 0, len(list.Models))
		for _, model := range list.Models {
			// Reasoning levels are model variants: the picker lists the model
			// once and offers the levels as its effort, so a choice carries
			// the #level suffix only when the user raises it.
			levels := make([]string, 0, len(model.Variants))
			for _, variant := range model.Variants {
				levels = append(levels, variant.ID)
			}
			options = append(options, ModelOption{
				Reference:   model.ID,
				Title:       model.Name,
				Levels:      levels,
				Unavailable: !model.Available,
				Reason:      model.Reason.Or(""),
				ProviderID:  model.ProviderID,
				Context:     model.Limits.Context,
			})
		}
		d.onMain(func() {
			d.mu.Lock()
			d.models = options
			d.modelsGeneration++
			d.mu.Unlock()
		})
	}()
}

// refreshModelCatalog re-reads the active server's catalog after a write that
// changes what the picker offers — a provider, its credential, or a model
// overlay. It forgets the server's tried mark first, so the fetch runs even
// though the server is already attached; the old list stays visible until the
// new one lands.
func (d *Desktop) refreshModelCatalog(server *clientcore.ServerCore) {
	if server == nil {
		return
	}
	d.mu.Lock()
	delete(d.modelsTried, server.ID())
	d.mu.Unlock()
	d.refreshModels()
}

// syncModels refetches the catalog when the composer's workspace changed: a
// project's config may overlay the global one, so the picker asks for the
// workspace its session drafts in. The fetched workspace's mark makes the
// comparison; a fetch in flight holds its mark until it lands, and the next
// frame refetches if it answered for an older workspace.
func (d *Desktop) syncModels() {
	workspace := d.composerWorkspace()
	d.mu.Lock()
	fetching := d.activeServerID != "" && d.modelsTried[d.activeServerID]
	fetched := d.modelsWorkspace
	d.mu.Unlock()
	if fetching || workspace == fetched {
		return
	}
	d.refreshModels()
}

// sendPrompt admits one prompt through the optimistic overlay and releases
// the composer when the send settles. A refusal restores the draft — the
// held-queue send's failure path behaves the same — and says why.
func (d *Desktop) sendPrompt(text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
	if d.maybeConfirmHeldQueue(text, delivery, files) {
		return
	}
	// The prompt joins its workspace's history the moment it leaves the
	// composer, wherever the prompt lands.
	if workspace := d.composerWorkspace(); workspace != "" {
		d.recordPrompt(workspace, text)
	}
	server, session, ok := d.activeSession()
	if ok {
		sessionID := string(session.Session.ID)
		refs := make([]clientcore.AttachmentRef, 0, len(files))
		for _, file := range files {
			refs = append(refs, file.Ref)
		}
		result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
			Text:        text,
			Delivery:    delivery,
			Attachments: refs,
		})
		go func() {
			settled := <-result
			d.onMain(func() {
				d.composer.sending = false
				if settled.Err == nil || d.activeSessionID != sessionID {
					// A session switch reset the composer to its new scope.
					return
				}
				d.composer.noticeText = msgNow("composer.sendFailed", map[string]any{"error": settled.Err.Error()})
				d.composer.RestoreDraft(text, nil)
				d.composer.attachments = files
				d.composer.focus()
			})
		}()
		return
	}
	server, serverID, ok := d.activeServer()
	if !ok || d.draftWorkspace == "" {
		return
	}
	d.sendDraft(server, serverID, d.draftWorkspace, text, delivery, files)
}

// interrupt stops the active session's execution.
func (d *Desktop) interrupt() {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.Interrupt(context.Background(), session.Session.ID)
	}()
}

// attachFiles opens the picker and hands the chosen paths to the shared
// attach pipeline, so a chip is a real attachment reference before it
// shows. The picker blocks until it is dismissed and each upload is a
// network round trip — one request timeout apiece — so the work runs off
// the UI thread and the files are handed back through deliver on it: the
// window keeps answering while the picker is open and the uploads run. A
// failed pick or upload is dropped the way the composer dropped the error
// before.
func (d *Desktop) attachFiles(deliver func([]AttachedFile)) {
	if d.cfg.PickFiles != nil {
		// The injected picker answers at once (tests drive it inline), so
		// its files land on the calling thread, like the view's own.
		files, err := d.cfg.PickFiles()
		if err != nil {
			return
		}
		deliver(files)
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:    msgNow("composer.attach", nil),
			Multiple: true,
		})
		if err != nil {
			return // the user cancelled the picker, or it failed
		}
		d.onMain(func() { d.attachPaths(paths, deliver) })
	}()
}

// applyModel applies one model selection to the open session. A refusal
// clears the picker: the session's model never lies. In a draft the pick is
// held for the session the first prompt creates, in the composer store.
// Every explicit pick is remembered: the next composer without a pick of
// its own preselects it, as the reference's recent list does.
func (d *Desktop) applyModel(reference string) {
	d.pushRecentModel(reference)
	if d.draftWorkspace != "" {
		workspace := d.draftWorkspace
		if draft := d.currentDraft(); draft != nil {
			draft.model = reference
			d.applyComposerDraftEntry(d.draftWorkspace, d.composer.prompt(), reference, draft.agent)
		}
		// Remember the manual pick on the project in the server right away,
		// even before this draft creates its session. Non-fatal if offline:
		// session creation or its UpdateSession records it again.
		if reference != "" {
			if server, _, ok := d.activeServer(); ok {
				go func() {
					_, _ = server.Connection().SetWorkspaceModel(context.Background(),
						clientcore.ParseID(workspace), reference)
				}()
			}
		}
		return
	}
	server, session, ok := d.activeSession()
	if !ok || reference == "" {
		return
	}
	go func() {
		_, err := server.Connection().UpdateSession(context.Background(),
			session.Session.ID, clientcore.UpdateSessionModel(reference))
		if err != nil {
			d.onMain(func() { d.composer.model = "" })
		}
	}()
}

// createDefaultSession opens the draft the New session action targets: the
// open draft, the current session's workspace, or the server's first
// workspace. The session itself is created by the draft's first prompt.
func (d *Desktop) createDefaultSession() {
	d.closeAutomationsView()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	if d.draftWorkspace != "" {
		d.prepareProjectDraft(d.draftWorkspace)
		return
	}
	if _, proj, open := d.activeSession(); open {
		d.prepareProjectDraft(string(proj.Session.WorkspaceID))
		return
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		d.quickAddWorkspace()
		return
	}
	d.prepareProjectDraft(string(workspaces[0].ID))
}

// selectSession focuses one session: the connection syncs it and the
// content area shows its projection. The composer's draft follows the
// workspace, so the scope swap carries it; the per-session UI state stays
// memory-only.
func (d *Desktop) selectSession(sessionID string) {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.closeAutomationsView()
	d.leaveDraft()
	d.mu.Lock()
	d.activeSessionID = sessionID
	d.restoredSessionID = ""
	server := d.activeServerID
	d.mu.Unlock()
	// Opening the session is seeing it: its waiting intents drop, so the
	// tray stops counting what is on screen.
	if sessionID != "" {
		d.core.MarkAttentionSeen(server, clientcore.ID(sessionID))
		if serverCore, err := d.core.Server(server); err == nil {
			// The unread marker clears the same way: seeing the session is
			// reading it.
			serverCore.MarkSessionRead(clientcore.ID(sessionID))
		}
	}
	d.updateSessionFocus()
	d.jobOutput.open = false
	d.jobOutput = desktopJobOutput{}
	d.syncComposerScope()
	d.transcript = newTranscript()
	d.clearSheet()
	d.clearPanel()
	d.saveNavigation()
}

// saveNavigation records where the user is.
func (d *Desktop) saveNavigation() {
	d.mu.Lock()
	state := clientcore.SaveState{Tab: d.saveState.State().Tab}
	state.Server = d.activeServerID
	if d.activeSessionID != "" {
		state.Session = clientcore.ParseID(d.activeSessionID)
	}
	d.mu.Unlock()
	_ = d.saveState.Set(state)
}

// saveNavigationAsync runs saveNavigation off the caller without letting a
// queued goroutine write into a directory after teardown/cleanup starts.
func (d *Desktop) saveNavigationAsync() {
	d.navSaveWG.Add(1)
	go func() {
		defer d.navSaveWG.Done()
		d.saveNavigation()
	}()
}

// activeServer returns the active attached server.
func (d *Desktop) activeServer() (*clientcore.ServerCore, string, bool) {
	d.mu.Lock()
	serverID := d.activeServerID
	d.mu.Unlock()
	if serverID == "" {
		return nil, "", false
	}
	server, err := d.core.Server(serverID)
	if err != nil {
		return nil, "", false
	}
	return server, serverID, true
}

// activeSession returns the attached server and the open session's
// projection.
func (d *Desktop) activeSession() (*clientcore.ServerCore, clientcore.SessionProjection, bool) {
	server, _, ok := d.activeServer()
	if !ok {
		return nil, clientcore.SessionProjection{}, false
	}
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	if sessionID == "" {
		return nil, clientcore.SessionProjection{}, false
	}
	proj, ok := server.Session(clientcore.ParseID(sessionID))
	return server, proj, ok
}

// Quit ends the app: it warns about active executions first, then detaches
// the core and stops only a child this app spawned. An attached server
// keeps running.
func (d *Desktop) Quit() {
	d.mu.Lock()
	if d.quitting {
		d.mu.Unlock()
		return
	}
	d.quitting = true
	busy := d.hasActiveExecutionLocked()
	d.mu.Unlock()
	if busy && !d.confirmQuit() {
		d.mu.Lock()
		d.quitting = false
		d.mu.Unlock()
		return
	}
	d.finishQuit()
}

// finishQuit closes the core and stops only a child this app spawned. An
// attached server keeps running.
func (d *Desktop) finishQuit() {
	d.mu.Lock()
	u := d.updater
	d.mu.Unlock()
	if u != nil {
		u.Close()
	}
	_ = d.core.Close()
	if d.managed != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = d.managed.Stop(ctx)
	}
}

// confirmQuit asks the user; the injected hook wins, the dialog follows.
func (d *Desktop) confirmQuit() bool {
	if d.cfg.ConfirmQuit != nil {
		return d.cfg.ConfirmQuit()
	}
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Title:   msgNow("app.quit.title", nil),
		Message: msgNow("app.quit.body", nil),
		Buttons: []string{msgNow("app.menu.quit", nil), msgNow("common.cancel", nil)},
	})
	if err != nil {
		return false
	}
	return result.Button == 0
}

// hasActiveExecutionLocked reports whether any session runs, focused or
// not: a session's summary stays busy while an execution is open, and the
// summary list covers every session the server carries. It runs with mu
// held.
func (d *Desktop) hasActiveExecutionLocked() bool {
	for _, serverID := range d.core.Servers() {
		server, err := d.core.Server(serverID)
		if err != nil {
			continue
		}
		for _, summary := range server.Summaries() {
			if string(summary.Status) == "busy" {
				return true
			}
		}
	}
	return false
}

// onMain runs fn on the UI thread when the window is up, and inline when
// there is none (tests drive the view without an app loop).
func (d *Desktop) onMain(fn func()) {
	if d.win != nil {
		d.win.Update(func() {
			fn()
		})
		return
	}
	d.viewMu.Lock()
	defer d.viewMu.Unlock()
	fn()
}

// subscribe repaints the window on core and managed-child changes. The
// signals are coalesced, so a burst repaints once. A shell without a
// managed child — an attach-only desktop — subscribes to the core alone.
func (d *Desktop) subscribe() {
	coreSignals, cancelCore := d.core.Subscribe()
	go func() {
		defer cancelCore()
		for range coreSignals {
			d.onMain(func() {})
		}
	}()
	if d.managed == nil {
		return
	}
	managedSignals, cancelManaged := d.managed.Subscribe()
	go func() {
		defer cancelManaged()
		for range managedSignals {
			d.onMain(func() {})
		}
	}()
}
