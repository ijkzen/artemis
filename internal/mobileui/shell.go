package mobileui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/devicefacts"
	"github.com/ijkzen/artemis/internal/version"
)

// DefaultMobilePaths returns the mobile app's own files: the registry, the
// navigation save state, and the preference file, under the platform's
// per-user application data directory. A mobile app attaches to paired
// servers only; it owns no server.
func DefaultMobilePaths() (registry, saveState, prefs string, err error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", "", "", fmt.Errorf("mobileui: locate the app data directory: %w", err)
	}
	home := filepath.Join(base, "artemis", "mobile")
	return filepath.Join(home, "registry.json"),
		filepath.Join(home, "savestate.json"),
		filepath.Join(home, prefsFile),
		nil
}

// MobileConfig configures the mobile shell.
type MobileConfig struct {
	// RegistryPath, SaveStatePath, and PrefsPath name the app's three
	// durable files. Defaults come from DefaultMobilePaths.
	RegistryPath  string
	SaveStatePath string
	PrefsPath     string
	// Secrets stores the servers' device tokens outside the registry. Nil
	// uses the platform's credential store; tests inject a memory store.
	Secrets clientcore.TokenStore
	// PickFiles replaces the attachment picker (tests inject): its files
	// land as chips at once. Nil opens the system document picker
	// (mygo.Dialog.Open), whose local files go through the draft/session
	// upload pipeline.
	PickFiles func() ([]AttachedFile, error)
	// Notify posts one attention notification (tests inject a recorder).
	// Nil uses the platform's system notifications when the app is running.
	Notify Notifier
	// Commands and Models feed the composer's slash and model catalogs.
	Commands func() []SlashCommand
	Models   func() []ModelOption
}

// Mobile is the mobile client shell: one client core over paired servers,
// the bottom-tab phone layout and the three-pane tablet layout, the Sessions
// router, and the composer. It is remote-only: no bundled server, no managed
// child, no interactive terminal. It never resumes work, and treats the
// server as the only source of truth for conversations.
type Mobile struct {
	worktreeState mobileWorktreeUI
	cfg           MobileConfig
	core          *clientcore.Core
	registry      *clientcore.Registry
	saveState     *clientcore.SaveStateFile
	composer      *mobileComposer
	automations   *clientui.AutomationsController

	// prefsPath is the preference file's path; prefs is the loaded file,
	// mu-guarded because a change writes the file off the UI thread.
	prefsPath string
	prefs     mobilePrefs
	// updater handles Android APK update checks, downloads, and install
	// requests; created lazily or started in startApp. updatePromptOpen and
	// updatePromptVersion are UI-thread sheet state.
	updater             *mobileUpdater
	updatePromptOpen    bool
	updatePromptVersion string

	// openFileDialog opens the system's multi-file document picker; tests
	// stub it. Defaults to mygo.Dialog.Open.
	openFileDialog func(mygo.OpenDialogOptions) ([]string, error)

	win *mygo.Window

	// editorID is the opaque identity this shell's queue edit locks carry,
	// generated per process for this editor instance.
	editorID string

	// viewMu serializes view builds with main-thread callbacks when tests run
	// without a window.
	viewMu sync.Mutex

	// nav is the shell's navigation and view state. The view builds on the
	// UI thread and the lifecycle calls come from hooks and goroutines, so
	// mu guards it.
	mu  sync.Mutex
	tab int // 0 sessions, 1 automations, 2 settings
	// Sessions and Settings each route on their own official ui.Router so
	// switching tabs keeps each tab's stack; lastSessionsLoc / lastSettingsLoc
	// record what syncRouterState last mirrored into shell fields.
	sessionsRouter   *ui.Router
	settingsRouter   *ui.Router
	lastSessionsLoc  string
	lastSessionsPath string
	lastSettingsLoc  string
	restoringNav     bool
	curSessionsPath  string
	curSettingsPath  string
	pendingNavOps    []pendingRouterNav
	filter           string
	activeServerID   string
	activeSessionID  string
	serverNames      map[string]string

	// shownSession and shownRevision mirror what the transcript last
	// rendered: a session change or a core revision bump replaces the rows.
	shownSession  string
	shownRevision uint64

	// The view-thread state: the fields below are only touched from the view
	// build and the clicks inside it, which run on the UI thread alone.
	switcherOpen bool
	wsCollapsed  map[string]bool
	// sessionLimits pages one project's root sessions five at a time
	// (DESIGN.md §5.3), and sessionsLoadingSince marks when the initial
	// session-list wait began so skeleton rows appear only after 300 ms
	// (PERF-04). View-thread state.
	sessionLimits        map[string]int
	sessionsLoadingSince time.Time
	// workspacesRefresh and sessionsRefresh drive MyGo's native pull-to-refresh
	// indicators on the project list and a project's session list. View-thread
	// state; only the async completion touches them through onMain.
	workspacesRefresh ui.RefreshState
	sessionsRefresh   ui.RefreshState
	// bindPullRefresh overrides the pull-to-refresh binding for view-thread
	// tests. Nil uses MyGo's Element.PullToRefresh directly. Tests sharing a
	// process inject it because MyGo v0.11.1's PullToRefresh writes the
	// package-global refreshPainter on every call, which races with parallel
	// Testers' paints under -race; one sequential test links the native painter.
	bindPullRefresh func(key string, e ui.Element, s *ui.RefreshState) bool
	transcript      mobileTranscript
	// open keeps the collapsible rows' state across streaming rebuilds, and
	// scroll keeps the transcript rows' scroll places: a streaming thought
	// follows its newest text in both.
	open   map[string]*bool
	scroll map[string]*ui.ScrollState
	// running mirrors which turns ran in the previous frame, so a finished
	// turn folds its work as the reference does; copied and copySeq hold the
	// transient copy confirmation.
	running map[string]bool
	copied  map[string]bool
	copySeq uint64

	// The new-session drafts, view-thread only: one per workspace, keyed by
	// workspace ID. titleHints are the provisional row titles — the first
	// message's excerpt — until the server's generated title arrives.
	drafts     map[string]*mobileDraft
	titleHints map[string]string

	// The attachment viewers' state: the open lightbox and the text
	// preview dialog. UI-thread state; the fetches report back onMain.
	attViewerGen     int
	attLightboxOpen  bool
	attLightboxIndex int
	attItems         []clientui.LightboxItem
	attRefs          []attachmentRef
	attLightbox      clientui.LightboxState
	imgStore         *clientui.ImageStore
	attTextOpen      bool
	attText          *textAttachment

	projectEditor            *clientui.ProjectEditorDraft
	lastOpenSheetMode        string
	lastOpenSheetDraft       *clientui.ProjectEditorDraft
	lastOpenSheetTarget      clientcore.ID
	prepareDraftGen          uint64
	filesPanelRoot           string
	fileSearch               mobileFileSearchCache
	defRootSel               map[string]string
	defRootOpen              map[string]*bool
	workspaceMode            string
	workspaceTarget          clientcore.ID
	workspaceRootDraft       string
	workspaceNameDraft       string
	workspaceBusy            bool
	workspaceErr             string
	workspaceImportBusy      bool
	workspaceOverview        *clientcore.WorkspaceOverview
	workspaceOverviewGate    clientcore.FetchGate
	workspaceShowHidden      bool
	workspaceBrowse          *clientcore.ServerDirectoryList
	workspaceBrowseTarget    string
	workspaceBrowseBusy      bool
	workspaceBrowseError     string
	workspaceBrowseGen       int
	workspaceFolderList      ui.ListState
	workspaceFolderSelected  int
	workspaceFolderListReset bool
	workspaceOpenAfterClick  string
	workspaceOpenNext        string
	workspaceHeaderH         float32
	workspaceFooterH         float32

	// The Servers settings' dialogs and drafts, mirroring the desktop's
	// shape: the SSH bootstrap form/task, the paste-link draft, the invite,
	// the rename target, and the two removal confirmations.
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
	sshSyncKeys         []sshSyncKeyEntryMobile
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
	sshStorePaired      func(*clientcore.SSHPairedServer) (string, error)
	sshPendingSelectID  string
	pasteOpen           bool
	pasteLink           string
	lastPairLink        string
	lastPairAt          time.Time
	pasteErr            string
	// The relay sheet: opens by reading the current stanza into relaySaved;
	// read-only when configured, edit on Edit, read-only again on submit.
	// Form bindings are view-thread owned; worker outcomes land under mu.
	relayOpen     bool
	relayForm     mobileRelayForm
	relaySaved    clientkit.RelayStanzaInfo
	relayEditing  bool
	relayLoading  bool
	relayLoaded   bool
	relayClearAsk bool
	relayLoadSeq  uint64
	relayBusy     bool
	relayErr      string
	relayNote     string

	// QR code scanner overlay for pairing a new server. State and the active
	// preview session are guarded by mu; async workers and camera callbacks
	// carry a scanSeq token so closed or superseded sessions cannot act.
	scannerBackend scannerBackend
	scanOpen       bool
	scanState      string
	scanPermErr    string
	scanSession    scannerSession
	scanSeq        uint64
	scanInvalid    bool

	// The paste sheet's join, mirroring the desktop's confirmation screen:
	// the parsed payload, its probe, and the claim, under mu with the
	// workers recording their outcomes.
	pastePayload        clientkit.PairingPayload
	pasteStage          string // "", "probing", "ready", "claiming", "done"
	pasteProbe          clientkit.PairProbe
	pasteClaimed        string
	inviteOpen          bool
	renameOpen          bool
	renameErr           string
	renameBusy          bool
	renameValue         string
	renameServerID      string
	renameDeviceID      string
	removeServerOpen    bool
	removeServerID      string
	removeDeviceOpen    bool
	removeDeviceRevoked bool
	removeDeviceID      string
	removeDeviceName    string

	// The active server's paired devices and the minted pairing, per
	// server, under mu; the invites refetch the devices on the outcome.
	serverDevices map[string][]serverDeviceRow
	devicesTried  map[string]clientcore.FetchGate
	devicesErr    string
	pairLinks     map[string]string
	pairCodes     map[string]string
	pairBusy      bool
	pairErr       string

	// The MCP page's state: the workspace's servers and the fetch outcome
	// under mu, with the create/edit form, search query, failure details,
	// and removal confirmation beside them.
	mcpList          map[string][]mobileMCPServer
	mcpTried         map[string]clientcore.FetchGate
	mcpErr           string
	mcpQuery         string
	mcpFormOpen      bool
	mcpForm          clientcore.MCPFormState
	mcpFormEdit      string
	mcpFormWorkspace string
	mcpFormJSON      bool
	mcpFormJSONText  string
	mcpFormAdvanced  bool
	mcpVersionOpen   bool
	mcpFormBusy      bool
	mcpFormErr       string
	mcpFailureOpen   bool
	mcpFailureTitle  string
	mcpFailureErr    string
	mcpFailureDiag   string
	mcpRemoveOpen    bool
	mcpRemoveName    string
	mcpRemoveBusy    bool
	// The resources dialog: the open server's listing, its fetch outcome,
	// and the read's result, fetched and read off the UI thread under mu.
	mcpResourcesName   string
	mcpResourcesServer *clientcore.ServerCore
	mcpResourcesWS     string
	mcpResources       []mobileMCPResource
	mcpResourcesErr    string
	mcpResourcesTried  bool
	mcpResourceRead    *mobileMCPResourceContent
	mcpResourceReadErr string
	mcpResourceReading string

	// The Settings pages' select menus' open flags, under mu beside the
	// fetched data; the select bindings are view-thread owned.
	appearanceSelectOpen bool
	localeSelectOpen     bool

	// The Agents page's defaults card: the outcome of its last write to the
	// server's global config, under mu. The values it shows are the
	// composer's config defaults (composerConfig). configDefaultWrites
	// counts the defaults writes issued and configDefaultSettled the ones
	// that returned: a config read that left with a write still out only
	// stamps its revision, never applying — the write's own read applies.
	configDefaultErr     string
	configDefaultNote    string
	configDefaultWrites  uint64
	configDefaultSettled uint64

	// The Providers page's state, the desktop page's shape: the fetched
	// list, the selected provider's document and models, and the save
	// feedback under mu; the forms' fields are view-thread owned through
	// their bindings.
	providers                  []mobileProviderRow
	providersTried             map[string]clientcore.FetchGate
	providersErr               string
	providersNote              string
	providerSearch             string
	providerOpenID             string
	providerCreating           bool
	providerReturn             string
	providerDoc                *mobileProviderDocState
	providerDocLoading         bool
	providerDocLoadingID       string
	providerDocErr             string
	providerModels             []mobileProviderModel
	providerModelsLoading      bool
	providerModelsErr          string
	providerModelsRevision     string
	providerDocFetchedStamp    int64
	providerModelsFetchedStamp int64
	providerModelsExpanded     bool
	providerSaving             bool
	providerSent               mobileProviderForm
	providerSaveQueued         bool
	providerIdleToken          uint64
	providerFeedback           *mobileProviderFeedback
	providerFeedbackToken      uint64
	providerCredentialVisible  bool
	providerCredReset          bool
	providerCreate             mobileProviderCreateForm
	providerCreateRevision     string
	providerCreateErr          string
	providerCreateBusy         bool
	providerCreateField        string
	providerProtocolOpen       bool
	providerConfirmOpen        bool
	providerConfirm            *mobileProviderConfirm
	providerDraftDiscardOpen   bool
	modelOpen                  bool
	modelDialog                mobileModelDialogState
	modelConfirmOpen           bool
	modelConfirm               *mobileModelConfirm
	settingsFocus              string
	settingsSearchOpen         bool
	settingsSearchQuery        string
	settingsSearchFocus        bool
	settingsJumpKey            string
	settingsJumpAt             time.Time
	settingsJumpScrolled       bool

	// The Skills page's state: the fetched catalog per workspace and the
	// fetch outcome under mu; the scope, the search, the banners' open
	// flags, and the forms' fields are view-thread owned.
	skillScope       string
	skillSelectOpen  bool
	skillSearch      string
	skillList        map[string][]mobileSkillView
	skillTried       map[string]clientcore.FetchGate
	skillErr         string
	skillDiagnostics []mobileSkillDiagnostic
	skillDiagOpen    bool
	skillDetailOpen  bool
	skillDetailID    string
	skillDeleteOpen  bool
	skillDeleteID    string
	skillDeleteBusy  bool
	skillForm        mobileSkillCreateForm
	skillFormOpen    bool
	skillFormTried   bool
	skillFormBusy    bool
	skillFormErr     string

	// The Commands page's state, the Skills page's shape: the fetched
	// definitions per workspace and the fetch outcome under mu; the scope,
	// the search, and the form's fields are view-thread owned.
	commandScope          string
	commandSelectOpen     bool
	commandFormSelectOpen bool
	commandSearch         string
	commandList           map[string][]mobileCommandView
	commandTried          map[string]clientcore.FetchGate
	commandErr            string
	commandForm           mobileCommandEditForm
	commandFormEdit       string
	commandFormOpen       bool
	commandFormBusy       bool
	commandFormErr        string
	commandDeleteOpen     bool
	commandDeleteID       string
	commandDeleteBusy     bool

	// The Agents page's state, the definition pages' shape: the fetched
	// profiles per workspace and the fetch outcome under mu; the search,
	// the row menus' flags, and the form's fields are view-thread owned.
	agentList       map[string][]mobileAgentView
	agentTried      map[string]clientcore.FetchGate
	agentErr        string
	agentQuery      string
	agentRowMenus   map[string]*boolRef
	agentForm       mobileAgentEditForm
	agentFormEdit   string
	agentFormOpen   bool
	agentFormBusy   bool
	agentFormErr    string
	agentSelectOpen bool
	// agentModelPickers holds one sheet open flag and ModelPickerState per
	// override row ("row:<workspace>/<id>") and for the form ("form").
	// View-thread only, like agentRowMenus.
	agentModelPickers map[string]*agentModelPickerUI
	// agentToolsOpen holds stable *bool open pointers per usage group and
	// agent ID for CollapsibleBase's animated tool-list disclosures.
	agentToolsOpen  map[string]*bool
	agentDeleteOpen bool
	agentDeleteID   string
	agentDeleteBusy bool

	// The ask dock's state, view-thread only: the shown ask's ID (the oldest
	// pending approval or question), the handled-elsewhere notice, the
	// question draft, the replies this shell sent, the approval row's
	// selection and preview flags, its deny-note draft, the question
	// keyboard's cursor and focus, the reply error the card shows until
	// the next attempt, and the shown card's open flag. The flag is a fresh
	// pointer per ask: the sheet keys its persisted state by the pointer,
	// so each ask gets its own entrance.
	sheetAsk            string
	sheetNotice         string
	sheetDraft          *clientui.QuestionDraft
	sheetSent           map[string]bool
	sheetError          string
	sheetOpen           *bool
	approvalSel         int
	approvalCommandOpen bool
	approvalFileOpen    bool
	approvalFeedback    string
	questionCursor      int
	questionFocus       int

	// The composer's sources and their fetch marks, mirroring the desktop's
	// once-per-server discipline.
	models           []ModelOption
	modelsGeneration uint64
	// resolvedModels caches server-resolved default model pairs for the chip.
	resolvedModels  clientui.ModelResolutionStore
	modelsTried     map[string]bool
	modelsWorkspace string
	commands        map[string][]SlashCommand
	skills          map[string][]SkillOption
	// compacting names the sessions with a manual compaction request in
	// flight, so a second /compact tap does not race the first.
	compacting map[string]bool
	// composerStore persists unsent workspace drafts, recent models, and
	// prompt history across launches; composerScope tracks which workspace
	// scope the live composer currently holds.
	composerStore        *mobileComposerStore
	composerStorePath    string
	composerScope        string
	composerScopeDraft   bool
	composerFlushPending bool
	commandsTried        map[string]bool
	skillsTried          map[string]bool
	// composerConfig holds each server's redacted default model, default
	// agent, and per-agent model overrides for the composer's resolution;
	// configValuesTried marks the servers whose fetch already ran.
	// configValuesFetching holds a config read in flight and
	// configValuesDirty the follow-up a call during it is owed.
	composerConfig           map[string]composerConfigDefaults
	configValuesTried        map[string]bool
	configValuesFetching     bool
	configValuesFetchedStamp int64
	configValuesDirty        bool

	// The failure banner above the composer: the dismissals this shell
	// remembers, the failure currently rendered, the open details overlay,
	// and the transient copy confirmation. View-thread state.
	failureDismissed []string
	failureKey       string
	failureDetails   bool
	failureCopied    bool
	failureCopySeq   uint64

	// The job-output dialog opened from an activity row, UI-thread only.
	jobDialog mobileJobOutput

	// The context panel's per-workspace tab sets and the open target. The phone
	// opens the panel as a sheet, the tablet as a resizable right pane;
	// panelTab is the active tab kind.
	panelOpen         bool
	panelTab          string
	panelTabs         []string
	panelTabsByWS     map[string][]string
	panelTabByWS      map[string]string
	panelWorkspaceKey string
	panelAtts         map[string]*textAttachment
	// panelWFiles holds workspace file preview tab states keyed by
	// workspace ID + NUL + relative path (mu-guarded).
	panelWFiles     map[string]*mobileWorkspaceFile
	panelWidth      float32
	panelWidthShown float32
	panelWidthAt    time.Time
	// panelPlusPinned and panelOverview* are view-thread-only state for the
	// shared strip's DensityComfortable adaptation and its tab overview.
	panelPlusPinned       bool
	panelOverviewOpen     bool
	panelOverviewQuery    string
	panelOverviewFocus    bool
	panelOpenedAt         map[string]map[string]int64       // ws -> tab kind -> unix ms, mu-guarded
	panelRecentClosedTabs map[string][]mobileClosedPanelTab // ws -> newest first, mu-guarded
	// kanbanByWS holds each workspace's Kanban tab controller state (mu-guarded).
	kanbanByWS   map[string]*mobileKanbanState
	kanbanLastWS string
	// subagentTitles remembers the titles the activity capsule's rows
	// carried when their children opened, the summaries' titles otherwise.
	subagentTitles map[string]string
	menuFor        string
	// viewWidth is the last width the view built at, the tablet/phone
	// branch for actions that run outside the view (the activity capsule's
	// open-subagent row). View-thread state.
	viewWidth float32
	// reviewBySession caches one session's changes fetch per scope, the
	// desktop review tab's state; reviewBusy keeps a re-entry from starting
	// a second fetch, and reviewScope is the diff's baseline. The maps are
	// read and written on the UI thread and from onMain callbacks.
	reviewBySession map[string]*mobileReviewState
	reviewBusy      map[string]bool
	reviewScope     string
	// filesPanel is the Files tab's tree and preview state for one
	// workspace; filesTreeWidth is the tree split's in-memory width.
	filesPanel     *mobilePanelFiles
	filesTreeWidth float32
	// actionSheetOpen is the shared action sheet's flag (the row's or the
	// session page's, per menuFor) and deleteSessionID the session awaiting
	// its delete confirmation. Like menuFor, the view and the taps inside
	// it own these: they change on the UI thread alone.
	actionSheetOpen bool
	deleteSessionID string
	// deleteBusy and deleteErr are the in-flight and failed delete states
	// shown inside the confirmation dialog; deleteFooterH bounds the
	// dialog's scrollable message body to its measured footer. Touched on
	// the UI thread alone.
	deleteBusy    bool
	deleteErr     string
	deleteFooterH float32
	// heldQueueSend is the pending held-queue confirmation draft and its
	// frozen queue item IDs. Touched on the UI thread alone.
	heldQueueSend heldQueueSendState
	// workspaceEditorOpen is the workspace editor's sheet flag; the mode
	// and browse state it holds change on the UI thread alone.
	workspaceEditorOpen bool
	// sessionRenameOpen, renameID, and renameDraft are the session rename
	// sheet's flag, target, and draft; sessionRenameBusy and sessionRenameErr
	// keep a refused rename in the sheet with its reason and a working retry.
	// Touched on the UI thread alone.
	sessionRenameOpen bool
	renameID          string
	renameDraft       string
	sessionRenameBusy bool
	sessionRenameErr  string

	// pendingToast is queued by background completions (such as a clipboard
	// write) under mu and presented by the next view frame.
	pendingToast *ui.Toast

	started              bool
	startMu              sync.Mutex
	appRunning           bool
	notifyStop           func()
	pendingNotifyServer  string
	pendingNotifySession string
}

// NewMobile builds the shell without starting anything.
func NewMobile(cfg MobileConfig) (*Mobile, error) {
	clientui.UseZCodeTextRendering()
	if cfg.RegistryPath == "" || cfg.SaveStatePath == "" {
		registry, saveState, prefs, err := DefaultMobilePaths()
		if err != nil {
			return nil, err
		}
		if cfg.RegistryPath == "" {
			cfg.RegistryPath = registry
		}
		if cfg.SaveStatePath == "" {
			cfg.SaveStatePath = saveState
		}
		if cfg.PrefsPath == "" {
			cfg.PrefsPath = prefs
		}
	}
	if cfg.PrefsPath == "" {
		// An injected save state puts the preference file beside it, the
		// way the desktop's sits beside its registry: tests never write to
		// the platform's own data directory.
		cfg.PrefsPath = filepath.Join(filepath.Dir(cfg.SaveStatePath), prefsFile)
	}
	registry, err := clientcore.OpenRegistry(cfg.RegistryPath)
	if err != nil {
		return nil, err
	}
	sshKnownHosts, khErr := clientcore.OpenSSHKnownHosts(clientcore.SSHKnownHostsPathForRegistry(registry))
	if khErr != nil {
		return nil, khErr
	}
	saveState, err := clientcore.OpenSaveState(cfg.SaveStatePath)
	if err != nil {
		return nil, err
	}
	m := &Mobile{
		cfg:            cfg,
		registry:       registry,
		saveState:      saveState,
		composer:       newMobileComposer(),
		sessionsRouter: ui.NewRouter(sessionsRootPath), curSessionsPath: sessionsRootPath, curSettingsPath: settingsRootPath,
		settingsRouter: ui.NewRouter(settingsRootPath),
		openFileDialog: mygo.Dialog.Open,
		sshKnownHosts:  sshKnownHosts,
		scannerBackend: defaultScannerBackend(),
		kanbanByWS:     make(map[string]*mobileKanbanState),
	}
	m.prefsPath = cfg.PrefsPath
	m.prefs = loadPrefs(cfg.PrefsPath)
	m.composerStorePath = filepath.Join(filepath.Dir(cfg.PrefsPath), mobileComposerStoreFile)
	m.composerStore = loadMobileComposerStore(m.composerStorePath)
	m.panelWidth = m.prefs.PanelWidth
	if m.panelWidth <= 0 {
		m.panelWidth = rightPanelWidth
	}
	m.core = clientcore.NewCore(clientcore.CoreConfig{Limits: clientcore.MobileLimits()})
	m.automations = clientui.NewAutomationsController(func() {
		if m.win != nil {
			go m.onMain(func() {})
		}
	})
	m.automations.SetCallbacks(m.openAutomationSession, nil)
	m.editorID = queueEditorToken()
	m.composer.actions = m.composerActions()
	m.composer.queueEditor = m.editorID
	return m, nil
}

// Core exposes the shell's client core.
func (m *Mobile) Core() *clientcore.Core { return m.core }

// Run runs the mobile app: the one full-screen window and the lifecycle. It
// returns when the app quits.
func Run(cfg MobileConfig) error {
	m, err := NewMobile(cfg)
	if err != nil {
		return err
	}
	mygo.App.OnNotificationClick(func(id string) {
		intent, ok := mobileIntentOfNotificationID(id)
		if !ok {
			return
		}
		m.routeNotification(intent)
	})
	mygo.App.OnOpenURL(func(link string) {
		m.handlePairDeepLink(link)
	})
	mygo.App.WhenReady(func() { m.startApp() })
	return mygo.App.Run()
}

// startApp is the app's ready path: the data plane first, then the one
// window and the lifecycle hooks. The theme follows the system appearance,
// and the app carries its own light and dark values on top of it.
func (m *Mobile) startApp() {
	m.appRunning = true
	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		log.Printf("mobileui: start the app: %v", err)
		// The shell still opens: an unreachable server is a display state,
		// not a dead window.
	}
	m.subscribe()
	m.wireComposerSources()
	width, height := mobileWindowSize()
	m.win = mygo.NewWindow(mygo.WindowOptions{
		Title:   "Artemis",
		Width:   width,
		Height:  height,
		Content: uiView(m.view),
	})
	// The app going to the background suspends; coming back resumes. The
	// system's memory warning evicts the documented caches.
	mygo.App.OnDidResignActive(func() { m.onAppInactive() })
	mygo.App.OnDidBecomeActive(func() { m.onAppActive() })
	mygo.App.OnMemoryWarning(func() { m.MemoryPressure() })
	mygo.Network.OnChanged(func(status mygo.NetworkStatus) {
		if status.Online {
			m.NetworkOnline()
		}
	})
	m.win.Show()
	m.startMobileUpdates()
}

// Start brings the shell's data plane up: every server the registry carries
// attaches over its paired link, and the app reopens where the user was.
func (m *Mobile) Start(ctx context.Context) error {
	m.startMu.Lock()
	if m.started {
		m.startMu.Unlock()
		return nil
	}
	m.started = true
	m.startMu.Unlock()
	m.core.SetForeground(true)
	m.attachRegistry()
	m.restoreNavigation()
	m.startAttentionWatcher()
	return nil
}

// platformSecrets keeps device tokens in the platform's credential store
// (GLOSSARY: Device token — the client stores the value in the platform
// secret store; the registry never carries it). Where there is no store,
// reads and writes fail and the server must be paired again.
type platformSecrets struct{}

func (platformSecrets) Get(serverID string) (string, bool) {
	token, err := mygo.Secrets.Get(deviceSecretKey(serverID))
	if err != nil {
		return "", false
	}
	return string(token), true
}

func (platformSecrets) Put(serverID, token string) error {
	return mygo.Secrets.Set(deviceSecretKey(serverID), []byte(token))
}

func (platformSecrets) Delete(serverID string) error {
	return mygo.Secrets.Delete(deviceSecretKey(serverID))
}

// deviceSecretKey names one server's token in the store.
func deviceSecretKey(serverID string) string {
	return "artemis-server-" + serverID
}

// secrets returns the device-token store: the injected one, or the
// platform's credential store.
func (m *Mobile) secrets() clientcore.TokenStore {
	if m.cfg.Secrets != nil {
		return m.cfg.Secrets
	}
	if store, ok := clientcore.SecretsFileFromEnv(); ok {
		return store
	}
	return platformSecrets{}
}

// mobileWindowSize names the one window's initial DIP size on desktop
// hosts: phone-sized by default, with ARTEMIS_MOBILE_WINDOW_SIZE
// ("1024x768") overriding it for tablet layouts and e2e runs. Phone OS
// windows are full screen and ignore these.
func mobileWindowSize() (int, int) {
	const defW, defH = 390, 844
	raw := strings.TrimSpace(os.Getenv("ARTEMIS_MOBILE_WINDOW_SIZE"))
	parts := strings.Split(raw, "x")
	if len(parts) != 2 {
		return defW, defH
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w < 320 || h < 480 {
		return defW, defH
	}
	return w, h
}

// attachRegistry attaches every server the registry carries, each over its
// pinned link with its device token. A server that fails to attach stays in
// the registry; its connection's own state machine reports the reason in the
// switcher.
func (m *Mobile) attachRegistry() {
	for _, entry := range m.registry.Servers() {
		if _, err := m.core.Server(entry.ID); err == nil {
			continue // already attached this launch
		}
		if _, err := m.attachEntry(entry); err != nil {
			log.Printf("mobileui: attach %s: %v", entry.Name, err)
			continue
		}
		m.setServerName(entry.ID, entry.Name)
	}
	m.mu.Lock()
	if m.activeServerID == "" {
		for _, entry := range m.registry.Servers() {
			if _, err := m.core.Server(entry.ID); err == nil {
				m.activeServerID = entry.ID
				break
			}
		}
	}
	m.mu.Unlock()
}

// attachEntry wires one registry entry into the core: pinned TLS, the
// entry's device token from the secret store, and the link kind it was
// paired with. A relay-linked server rides the relay transport with the
// relay ticket from its own secret slot.
func (m *Mobile) attachEntry(entry clientcore.ServerEntry) (*clientcore.ServerCore, error) {
	pin, err := clientcore.ParsePin(entry.Pin)
	if err != nil {
		return nil, err
	}
	limits := clientcore.MobileLimits()
	cfg := clientkit.ConnectionConfig{
		Endpoint:            entry.Endpoint,
		Pin:                 pin,
		Tokens:              clientcore.TokenSourceFor(m.secrets(), entry.ID),
		Link:                entry.Link,
		UserAgent:           "artemis-mobile/" + version.Version,
		FastPathBuffer:      limits.BufferEvents,
		FastPathBufferBytes: limits.BufferBytes,
	}
	if entry.Link == clientcore.LinkRelay {
		if entry.RelayID == "" {
			return nil, errors.New("mobileui: the relay-linked server carries no relay id")
		}
		transport, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
			URL:     entry.Endpoint,
			RelayID: entry.RelayID,
			Tickets: clientcore.RelayTicketSourceFor(m.secrets(), entry.ID),
			Pin:     pin,
		})
		if err != nil {
			return nil, fmt.Errorf("mobileui: build the relay transport: %w", err)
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
	server, err := m.core.AttachDevice(entry.ID, cfg, deviceIdentityFor(entry, clientkit.KindMobile))
	if err != nil {
		return nil, err
	}
	if err := server.Connection().Connect(); err != nil {
		m.core.Detach(entry.ID)
		return nil, err
	}
	return server, nil
}

// deviceIdentityFor pairs a registry entry with the device the pairing
// enrolled: the client reports its own facts on every live connection. An
// entry that carries no device ID reports nothing.
func deviceIdentityFor(entry clientcore.ServerEntry, kind string) clientcore.DeviceIdentity {
	if entry.DeviceID == "" {
		return clientcore.DeviceIdentity{}
	}
	return clientcore.DeviceIdentity{
		ID:   string(entry.DeviceID),
		Info: func() clientkit.DeviceInfo { return devicefacts.Local(kind) },
	}
}

// finishRemoveServer is the removal's UI half. It runs on the main thread;
// popToWorkspaces persists the navigation state synchronously once, leaving no
// background writer racing a closing shell (or a test's TempDir cleanup).
func (m *Mobile) finishRemoveServer(serverID string) {
	m.mu.Lock()
	removingActive := m.activeServerID == serverID
	if removingActive {
		m.activeServerID = ""
		m.activeSessionID = ""
	}
	m.mu.Unlock()
	if removingActive {
		m.drafts = nil
		m.titleHints = nil
	}
	m.composer.Reset()
	m.popToWorkspaces()
	m.clearMenu()
	m.panelOpen = false
}

// setServerName records an attached server's display name.
func (m *Mobile) setServerName(serverID, name string) {
	m.mu.Lock()
	if m.serverNames == nil {
		m.serverNames = map[string]string{}
	}
	m.serverNames[serverID] = name
	m.mu.Unlock()
}

// serverDisplayName is a switcher entry's label: a name the shell recorded,
// or the registry's, or a short identity.
func (m *Mobile) serverDisplayName(serverID string) string {
	m.mu.Lock()
	name := m.serverNames[serverID]
	m.mu.Unlock()
	if name != "" {
		return name
	}
	if entry, ok := m.registry.Get(serverID); ok && entry.Name != "" {
		return entry.Name
	}
	return shortID(serverID)
}

// shortID is a short identity for an unnamed server.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12] + "…"
	}
	return id
}

// onMain runs fn on the UI thread when the window is up, and inline when
// there is none (tests drive the view without an app loop).
func (m *Mobile) onMain(fn func()) {
	if m.win != nil {
		m.win.Update(fn)
		return
	}
	m.viewMu.Lock()
	defer m.viewMu.Unlock()
	fn()
}

// subscribe repaints the window on core changes. The signals are coalesced,
// so a burst repaints once.
func (m *Mobile) subscribe() {
	coreSignals, cancel := m.core.Subscribe()
	go func() {
		defer cancel()
		for range coreSignals {
			m.onMain(func() {})
		}
	}()
}
