package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/inboxlock"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/pty"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/internal/retention"
	"github.com/ijkzen/artemis/internal/safeurl"
	"github.com/ijkzen/artemis/internal/searchbin"
	"github.com/ijkzen/artemis/internal/serverrelay"
	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

// shutdownTimeout bounds graceful shutdown when the caller supplies no
// shorter deadline.
const shutdownTimeout = 10 * time.Second

// retentionInterval is how often the storage retention sweep repeats after
// startup. The storage model bounds sweeps at once per 24 hours rather than a
// polling loop.
const retentionInterval = 24 * time.Hour

// discoveryFile is written next to the state database when a TCP listener
// exists, so the managed desktop child can find its endpoint and pin.
const discoveryFile = "server.json"

// maxRequestBytes bounds a JSON request body. A larger body is refused with 413.
const maxRequestBytes = 1 << 20 // 1 MiB

// maxUploadRequestBytes bounds the attachment multipart body: one 20 MiB file
// plus multipart framing.
const maxUploadRequestBytes = media.MaxUploadBytes + (1 << 20)

// maxImportRequestBytes bounds the session import multipart body: one archive
// plus multipart framing.
const maxImportRequestBytes = state.MaxImportBytes + (1 << 20)

// bodyLimit applies the JSON body limit to every route except the two large
// multipart uploads, which have their own limits.
func bodyLimit(next http.Handler) http.Handler {
	jsonLimit := http.MaxBytesHandler(next, maxRequestBytes)
	uploadLimit := http.MaxBytesHandler(next, maxUploadRequestBytes)
	importLimit := http.MaxBytesHandler(next, maxImportRequestBytes)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/api/v1/attachments":
				uploadLimit.ServeHTTP(w, r)
				return
			case "/api/v1/sessions/import":
				importLimit.ServeHTTP(w, r)
				return
			}
		}
		jsonLimit.ServeHTTP(w, r)
	})
}

// Options configures a daemon instance.
type Options struct {
	// StateDir is the state directory. Empty means the caller must resolve
	// state.DefaultDir first.
	StateDir string
	// ConfigPath is an explicit high-precedence configuration file. Empty uses
	// the global and project sources only.
	ConfigPath string
	// Home is the user home the config manager reads compatibility directories
	// from. Empty uses os.UserHomeDir.
	Home string
	// ConfigHome is the user-wide Artemis configuration directory. Empty uses
	// os.UserConfigDir()/artemis.
	ConfigHome string
	// DisableConfigWatch stops the config manager's filesystem watcher right
	// after creation. Configuration resolution still reads source files from
	// disk on demand and through reload endpoints; only background push
	// notifications for out-of-band file edits stop. Production servers leave
	// this false; test servers that drive reloads explicitly can set it to
	// avoid fsnotify contention and handle churn under parallel runs.
	DisableConfigWatch bool
	// Listen is a TCP listen address. Empty starts no listener: the server is
	// driven through Handler, which is how the SDK embeds it.
	Listen string
	// PProfListen, when non-empty, serves standard net/http/pprof profiles on
	// a dedicated plaintext HTTP listener bound to a loopback address (for
	// example "127.0.0.1:6060" or "127.0.0.1:0"). Non-loopback addresses refuse
	// startup. It is separate from Listen, Handler, OpenAPI, and the relay
	// path, and defaults to disabled (ADR-0019).
	PProfListen string
	// MetricsListen, when non-empty, serves Prometheus text metrics at GET
	// /metrics on a dedicated loopback-only HTTP listener (ADR-0030). It is
	// separate from Listen, Handler, OpenAPI, SDK, and relay, and never enabled
	// from config files. Empty disables the listener and runtime telemetry
	// unless TelemetrySpansFile or caller Agent.Telemetry enables recording.
	MetricsListen string
	// TelemetrySpansFile, when non-empty and daemon-owned telemetry is created,
	// appends completed spans as JSON lines to this regular 0600 file through a
	// bounded non-blocking background exporter. CLI/env opt-in only, never set
	// from project/global config (ADR-0002, ADR-0030).
	TelemetrySpansFile string
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// Agent configures the session runtime. Its zero value uses the
	// provisional limits and the no-provider placeholder; tests inject a fake
	// provider here.
	Agent agent.Options
	// Permissions configures the rule layers and policies of the gate. The
	// zero value uses the built-in defaults; configuration loading feeds the
	// remaining layers in a later ticket.
	Permissions permission.Config
	// Jobs bounds background shell jobs. The zero value uses the documented
	// defaults.
	Jobs jobs.Limits
	// PTY bounds workspace terminals. The zero value uses the documented
	// defaults.
	PTY pty.Limits
	// QuestionTimeout bounds how long a question waits for an answer. Zero
	// disables the timeout until configuration loading lands.
	QuestionTimeout time.Duration
	// Credentials is the credential store. Nil opens the default store over
	// the state database. Tests inject a store over their own state database
	// here.
	Credentials *credential.Store
	// Catalog overrides the merged model catalog. Nil builds one over the
	// state directory with the embedded snapshot and the configured refresh.
	Catalog *catalog.Service
	// Hooks is the shared trusted in-process hook registry. When nil, Agent.Hooks
	// is used if set, otherwise a new empty registry is created. Callers may
	// register session or permission hooks on it before or after Start.
	Hooks *hook.Registry
}

// Server is one running daemon instance.
type Server struct {
	store    *state.Store
	runtime  *agent.Runtime
	config   *config.Manager
	catalog  *catalog.Service
	jobs     *jobs.Manager
	ptys     *pty.Manager
	mcp      *mcp.Manager
	token    *auth.LocalToken
	identity *tlsutil.Identity
	handler  http.Handler
	api      *Handler
	http     *http.Server
	listener net.Listener
	endpoint string

	// pprofHTTP serves the optional loopback-only debug profiles. It never
	// shares the API mux or handler.
	pprofHTTP     *http.Server
	pprofEndpoint string
	// metricsHTTP serves optional Prometheus metrics on its own loopback socket.
	metricsHTTP     *http.Server
	metricsEndpoint string
	// ownedTelemetry is non-nil only when daemon.Start created the recorder for
	// MetricsListen/TelemetrySpansFile. Caller-supplied Agent.Telemetry remains
	// owned and shut down by the caller.
	ownedTelemetry *telemetry.Recorder
	dir            string
	logger         *slog.Logger
	relayLeg       *serverrelay.Leg

	// legMu guards the relay leg the swap closes and restarts while the
	// server serves; baseCapabilities is the capability list without the
	// relay one, which the stanza decides.
	legMu            sync.Mutex
	baseCapabilities []string

	discoveryPath string
	rootCtx       context.Context
	cancel        context.CancelFunc

	shutdownOnce sync.Once
	shutdownErr  error
}

// Start opens the state directory, applies migrations, prepares the TLS
// identity and local token, and — when Listen is set — serves the API over
// TLS 1.3.
func Start(ctx context.Context, opts Options) (_ *Server, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if err := disableCoreDumps(); err != nil {
		logger.Warn("daemon: cannot disable core dumps", "error", err)
	}
	dir, err := state.EnsureDir(opts.StateDir)
	if err != nil {
		return nil, err
	}
	store, err := state.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, store.Close())
		}
	}()

	token, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		return nil, err
	}
	identity, err := tlsutil.LoadOrCreate(dir, listenHosts(opts.Listen))
	if err != nil {
		return nil, err
	}

	// Credentials live in the state database in plaintext (ADR-0013). The
	// store keeps them out of events, exports, logs, and child environments;
	// only the provider request that needs one reads the value. An unusable
	// store never stops the server: the credential endpoints report it as
	// unavailable instead.
	credentials := opts.Credentials
	if credentials == nil {
		credentials, err = credential.New(credential.Options{State: store, Logger: logger})
		if err != nil {
			logger.Warn("daemon: credential store unavailable", "error", err)
			credentials = nil
		}
	}
	if credentials != nil {
		logger.Info("daemon: credential store ready", "backend", credentials.Backend())
	}

	// Reconcile facts left open by a previous process before serving. This
	// appends the terminal events that close the old open executions (and
	// streaming messages / tool calls), while durable execution claims survive
	// for ResumeSuspended once the runtime starts.
	recovered, err := agent.Recover(ctx, store, logger)
	if err != nil {
		return nil, fmt.Errorf("daemon: recover runtime state: %w", err)
	}
	// The read tool may page Artemis-owned tool output and attachments, so
	// both roots exist before the first session.
	toolOutputDir := filepath.Join(dir, "tool-output")
	attachmentDir := filepath.Join(dir, "attachments")
	for _, root := range []string{toolOutputDir, attachmentDir} {
		if err := os.MkdirAll(root, state.DirMode); err != nil {
			return nil, fmt.Errorf("daemon: create %s: %w", root, err)
		}
		if err := state.SecureDir(root); err != nil {
			return nil, err
		}
	}
	// Loose tasks run in a dedicated directory under the state directory,
	// owned by a reserved workspace that is never listed as a project.
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, state.DirMode); err != nil {
		return nil, fmt.Errorf("daemon: create %s: %w", tasksDir, err)
	}
	if err := state.SecureDir(tasksDir); err != nil {
		return nil, err
	}
	if _, err := store.EnsureLooseWorkspace(ctx, tasksDir); err != nil {
		return nil, fmt.Errorf("daemon: ensure loose-task workspace: %w", err)
	}

	// Worktrees live beside the database. Git is required: without it the
	// capability is absent and the endpoints report it as unavailable. Startup
	// reconciliation reports rows that disagree with Git or the filesystem
	// before any request is served.
	worktrees, err := worktree.New(worktree.Options{
		Store:  store,
		Dir:    filepath.Join(dir, "worktrees"),
		Logger: logger,
	})
	if err != nil {
		logger.Warn("daemon: worktrees unavailable", "error", err)
		worktrees = nil
	} else if orphans, err := worktrees.Reconcile(ctx); err != nil {
		logger.Warn("daemon: reconcile worktrees", "error", err)
	} else if len(orphans) > 0 {
		logger.Warn("daemon: worktree reconciliation found orphans", "count", len(orphans))
	}
	// The shell PATH includes the pinned search binary only when its digest
	// verifies: embedded in release builds, or staged beside artemisd from
	// dev-pins.json in development builds. A tampered binary is never used.
	searchBinDir := ""
	if binDir, err := searchbin.EnsureDaemon(dir); err != nil {
		logger.Warn("daemon: bundled search unavailable", "error", err)
	} else {
		searchBinDir = binDir
	}

	publish := func(eventType, sessionID, workspaceID string, data protocol.EventData) {
		raw, err := json.Marshal(data)
		if err != nil {
			logger.Error("daemon: encode transient event", "type", eventType, "error", err)
			return
		}
		store.PublishTransient(state.NewTransientEvent(eventType, sessionID, workspaceID,
			protocol.EventVersion1, raw))
	}
	catalogService := opts.Catalog
	configManager := config.New(config.Options{
		Home:         opts.Home,
		ConfigHome:   opts.ConfigHome,
		ExplicitPath: opts.ConfigPath,
		Logger:       logger,
		Publish: func(event config.Event) {
			workspaceID := ""
			if event.WorkspaceRoot != "" {
				lookupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				workspaceID = workspaceIDForRoot(lookupCtx, store, event.WorkspaceRoot)
				cancel()
			}
			diagnostics := make([]protocol.ConfigDiagnosticData, 0, len(event.Diagnostics))
			for _, diagnostic := range event.Diagnostics {
				diagnostics = append(diagnostics, protocol.ConfigDiagnosticData{
					Severity: string(diagnostic.Severity),
					Code:     diagnostic.Code,
					Path:     diagnostic.Path,
					Source:   diagnostic.Source,
					Message:  diagnostic.Message,
				})
			}
			publish(protocol.EventConfigUpdated, "", workspaceID, &protocol.ConfigUpdatedData{
				Revision:    event.Revision,
				Scope:       string(event.Scope),
				WorkspaceID: workspaceID,
				Diagnostics: diagnostics,
			})
		},
	})
	defer func() {
		if retErr != nil {
			configManager.Close()
		}
	}()
	if opts.DisableConfigWatch {
		// Close joins the watch loop and closes its fsnotify watcher while
		// leaving the resolved configuration and on-demand resolution intact.
		configManager.Close()
	}
	// Existing workspaces are watched before the listener serves, so an edit
	// that happens during startup already increments the revision a turn
	// pins.
	watchExistingWorkspaces(ctx, store, configManager, logger)

	// A provider exists only when the user declared it: a stored provider
	// credential no configuration names can never be used, so it is removed
	// before the server serves its first request.
	purgeOrphanProviderCredentials(ctx, store, configManager, credentials, logger)

	// The model catalog merges the embedded models.dev snapshot with config
	// for the providers the user declared. It is built before the registry,
	// which asks it for catalog env names and model variants.
	var providers *registry.Registry
	if catalogService == nil {
		catalogService, err = catalog.New(catalog.Options{
			Dir:    dir,
			Logger: logger,
			Getenv: os.Getenv,
			Config: func(ctx context.Context, workspaceID string) (*config.Resolved, error) {
				if workspaceID == "" {
					return configManager.Global(), nil
				}
				workspace, err := store.GetWorkspace(ctx, workspaceID)
				if err != nil {
					return nil, err
				}
				return configManager.Resolve(workspace.Root), nil
			},
			Providers: func(ctx context.Context, workspaceID string) ([]catalog.Status, error) {
				if providers == nil {
					return nil, nil
				}
				views, err := providers.List(ctx, workspaceID)
				if err != nil {
					return nil, err
				}
				return catalogStatuses(views), nil
			},
		})
		if err != nil {
			logger.Warn("daemon: model catalog unavailable", "error", err)
			catalogService = nil
		}
	}

	// One hook registry is shared by prompt admission, the permission gate,
	// the tool runtime, the provider HTTP transport, and the agent runtime.
	hooks := opts.Hooks
	if hooks == nil {
		hooks = opts.Agent.Hooks
	}
	if hooks == nil {
		hooks = hook.NewRegistry()
	}

	// Providers resolve per workspace, so a project-declared loopback provider
	// and the global providers are both reachable. Adapters are cached by
	// config revision and credential source.
	providers = registry.New(registry.Options{
		Hooks: hooks,
		Resolve: func(ctx context.Context, workspaceID string) (*config.Resolved, error) {
			if workspaceID == "" {
				return configManager.Global(), nil
			}
			workspace, err := store.GetWorkspace(ctx, workspaceID)
			if err != nil {
				return nil, err
			}
			return configManager.Resolve(workspace.Root), nil
		},
		Credentials: credentials,
		Getenv:      os.Getenv,
		Logger:      logger,
		CatalogEnv:  catalogEnvFunc(catalogService),
		Model:       catalogModelFunc(catalogService),
	})

	// Turn contexts resolve instructions, agent profiles, the permitted skill
	// catalog, and command definitions from the pinned config revision.
	urlFetcher := safeurl.New(safeurl.Options{})
	turnContexts := contextsnapshot.New(contextsnapshot.Options{
		Store:      store,
		Config:     configManager,
		Home:       opts.Home,
		ConfigHome: opts.ConfigHome,
		Fetch:      urlFetcher.Fetch,
		ModelResolver: func(ctx context.Context, req contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
			legacy := contextsnapshot.ModelSelection{Model: firstNonEmpty(req.Override, req.AgentModel, req.SessionModel, req.DefaultModel)}
			if catalogService == nil {
				return legacy, nil
			}
			selection, err := catalogService.Resolve(ctx, catalog.ResolveRequest{
				WorkspaceID:               req.WorkspaceID,
				Override:                  req.Override,
				AgentModel:                req.AgentModel,
				SessionModel:              req.SessionModel,
				ConfigDefault:             req.DefaultModel,
				PreferMaxEffortOnFallback: req.HighestDefaultEffort,
			})
			if err != nil {
				if hasSources, sourceErr := catalogService.HasSources(ctx, req.WorkspaceID); sourceErr == nil && !hasSources {
					return legacy, nil
				}
				return contextsnapshot.ModelSelection{}, err
			}
			return contextsnapshot.ModelSelection{
				Model:         selection.Reference.String(),
				ContextWindow: selection.Model.Context,
				OutputLimit:   selection.Model.OutputLimit,
			}, nil
		},
	})

	globalSettings := configManager.Global().Settings
	var runtime *agent.Runtime
	jobsManager := jobs.New(jobs.Options{
		Dir:             toolOutputDir,
		Limits:          applyJobsLimitSettings(opts.Jobs, globalSettings.Limits),
		Logger:          logger,
		BackgroundStore: store,
		OnUpdate: func(job jobs.Snapshot) {
			publish(protocol.EventJobUpdated, job.SessionID, job.WorkspaceID, &protocol.JobUpdatedData{
				JobID:     job.ID,
				SessionID: job.SessionID,
				Status:    string(job.Status),
				Command:   job.Command,
				ExitCode:  job.ExitCode,
				Signal:    job.Signal,
				StartedAt: job.StartedMs,
				EndedAt:   job.EndedMs,
			})
		},
		OnComplete: func(job jobs.Completion) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var err error
			if job.NotificationID != "" {
				// Persisted background job: admit the note and delete its durable
				// marker in one transaction. If admission fails (for example a
				// full inbox), the terminal marker remains for restart recovery.
				bgStatus, output, errText := jobs.BackgroundResult(job.Snapshot, job.Tail)
				text := jobs.NotificationText(job.ID, job.Command, bgStatus, output, errText)
				_, _, err = store.AdmitBackgroundNotification(ctx, job.SessionID, job.NotificationID, text,
					protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: job.ID}, state.DefaultInboxLimit)
			} else {
				text := jobCompletionText(job)
				_, _, err = store.AdmitNote(ctx, job.SessionID, text, protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: job.ID}, state.DefaultInboxLimit)
			}
			if err != nil {
				logger.Warn("daemon: deliver job completion", "job", job.ID, "error", err)
				return
			}
			// A live completion is a steer item: an idle session starts an
			// execution, and a running turn picks it up at the next boundary.
			// (Restart-recovered shell notices never reach here and never wake.)
			if runtime != nil {
				runtime.Wake(ctx, job.SessionID, job.WorkspaceID)
			}
		},
	})
	ptyManager := pty.New(pty.Options{Limits: applyPTyLimitSettings(opts.PTY, globalSettings.Limits), Logger: logger})
	questions := question.NewBroker(question.Options{
		Logger:  logger,
		Publish: publish,
		Timeout: opts.QuestionTimeout,
	})
	// The inbox items' edit locks share the publisher, and they resolve the
	// workspace per session so a transient event publishes under it.
	locks := inboxlock.NewBroker(inboxlock.Options{
		Logger:  logger,
		Publish: publish,
		WorkspaceOf: func(sessionID string) string {
			workspace, err := store.SessionWorkspace(ctx, sessionID)
			if err != nil {
				return ""
			}
			return workspace
		},
	})
	// The MCP manager owns every stdio and Streamable HTTP connection. It is
	// created before the tool runtime so the runtime can advertise a
	// workspace's ready MCP tools through the dynamic provider.
	mcpManager := mcp.NewManager(mcp.ManagerOptions{
		Store:  store,
		Logger: logger,
		ConnectOptions: mcp.ConnectOptions{
			Logger: logger,
		},
		WorkspaceRoot: func(ctx context.Context, workspaceID string) (string, error) {
			workspace, err := store.GetWorkspace(ctx, workspaceID)
			if err != nil {
				return "", err
			}
			return workspace.Root, nil
		},
		// The manager's background transitions — a crash, a reconnect that
		// presents a different tool set — are the status changes a client
		// waits for, so they publish the same events the explicit action
		// paths publish.
		OnStatus: func(workspaceID, server string, report mcp.StatusReport, change mcp.StatusChange) {
			publish(protocol.EventMCPStatus, "", workspaceID, &protocol.MCPStatusData{
				Server:          server,
				WorkspaceID:     workspaceID,
				State:           string(report.State),
				Error:           report.Err,
				ToolCount:       int64(report.ToolCount),
				ProtocolVersion: report.ProtocolVersion,
			})
			if len(change.Added)+len(change.Removed)+len(change.Changed) > 0 {
				publish(protocol.EventMCPToolsChanged, "", workspaceID, &protocol.MCPToolsChangedData{
					Server:  server,
					Added:   change.Added,
					Removed: change.Removed,
					Changed: change.Changed,
				})
			}
			if change.ResourcesChanged {
				publish(protocol.EventMCPResourcesChanged, "", workspaceID, &protocol.MCPResourcesChangedData{
					Server: server,
				})
			}
		},
	})
	gate := permission.NewGate(permission.Options{
		Config:  opts.Permissions,
		Logger:  logger,
		Publish: publish,
		Hooks:   hooks,
		ListRules: func(ctx context.Context, workspaceID string) ([]permission.SavedRule, error) {
			rules, err := store.ListSavedRules(ctx, workspaceID)
			if err != nil {
				return nil, err
			}
			out := make([]permission.SavedRule, len(rules))
			for i := range rules {
				out[i] = permission.SavedRule{ID: rules[i].ID, Action: rules[i].Action, Resource: rules[i].Resource}
			}
			return out, nil
		},
		CreateRules: func(ctx context.Context, workspaceID string, rules []permission.NewRule, actor string) ([]permission.SavedRule, error) {
			inputs := make([]state.NewSavedRule, len(rules))
			for i := range rules {
				// The device that answered owns the rule; the local operator
				// is not a device and leaves the column empty.
				device := actor
				if device == permission.LocalActor {
					device = ""
				}
				inputs[i] = state.NewSavedRule{Action: rules[i].Action, Resource: rules[i].Resource, CreatedByDeviceID: device}
			}
			stored, err := store.CreateSavedRules(ctx, workspaceID, inputs)
			if err != nil {
				return nil, err
			}
			out := make([]permission.SavedRule, len(stored))
			for i := range stored {
				out[i] = permission.SavedRule{ID: stored[i].ID, Action: stored[i].Action, Resource: stored[i].Resource}
			}
			return out, nil
		},
		TouchRules: func(ctx context.Context, ids []string) error {
			return store.TouchSavedRules(ctx, ids)
		},
		// An "always" reply for an MCP tool re-pins its current definition, so
		// a changed tool is approved for exactly what the server now
		// advertises. The hook is per-workspace and per-tool: any other action
		// is ignored.
		OnAlways: func(ctx context.Context, workspaceID string, checks []permission.Check) {
			if mcpManager == nil {
				return
			}
			for _, check := range checks {
				for _, item := range mcpManager.Tools(workspaceID) {
					if item.Tool.ModelName != check.Action {
						continue
					}
					if err := mcpManager.Approve(ctx, workspaceID, item.Server, item.Tool.Name); err != nil {
						logger.Warn("daemon: re-pin an approved MCP tool",
							"server", item.Server, "tool", item.Tool.Name, "error", err)
					}
					break
				}
			}
		},
	})
	automationDispatcher := &automationDispatcher{store: store, logger: logger}
	automationService := automation.New(store, automationDispatcher, automation.Options{Logger: logger})
	tools := tool.NewRuntime(tool.Options{
		Gate:                  gate,
		Logger:                logger,
		Attachments:           attachmentStore{store: store},
		SearchBinDir:          searchBinDir,
		ShellPath:             globalSettings.Shell.Path,
		ShellDefaultTimeoutMs: globalSettings.Shell.DefaultTimeoutMs,
		ShellMaxTimeoutMs:     globalSettings.Shell.MaxTimeoutMs,
		ToolOutputMaxLines:    globalSettings.ToolOutput.MaxLines,
		ToolOutputMaxBytes:    globalSettings.ToolOutput.MaxBytes,
		EditPrefixStrip:       globalSettings.Harness.EditPrefixStrip,
		EditLineTrimmed:       globalSettings.Harness.EditLineTrimmed != nil && *globalSettings.Harness.EditLineTrimmed,
		Jobs:                  jobsManager,
		Questions:             questions,
		Todos:                 store,
		Automations:           automationService,
		Hooks:                 hooks,
		Dynamic:               mcpTools{manager: mcpManager, credentials: credentials},
	})

	agentOpts := applyAgentLimitSettings(opts.Agent, globalSettings)
	agentOpts = applyProviderLimitWorkspaceResolver(agentOpts, store, configManager)
	agentOpts = applyHarnessAgentSettings(agentOpts, globalSettings.Harness)
	agentOpts.Logger = logger
	agentOpts.Tools = tools
	agentOpts.PlanDir = definition.PlanDirectory(opts.Home)
	agentOpts.ForegroundJobs = jobsManager
	agentOpts.Hooks = hooks
	if agentOpts.Provider == nil {
		agentOpts.Provider = providers
	}
	agentOpts.ConfigRevision = func(ctx context.Context, workspaceID string) string {
		workspace, err := store.GetWorkspace(ctx, workspaceID)
		if err != nil {
			return ""
		}
		return configManager.Revision(workspace.Root)
	}
	agentOpts.ModelForSession = func(ctx context.Context, sessionID string) string {
		selection, err := resolveSessionModel(ctx, store, turnContexts, catalogService, sessionID)
		if err != nil {
			logger.Warn("daemon: resolve the session model", "session", sessionID, "error", err)
			return agentOpts.Model
		}
		if ref := selection.Reference.String(); ref != "" {
			return ref
		}
		return agentOpts.Model
	}
	agentOpts.ContextWindowForSession = func(ctx context.Context, sessionID string) int64 {
		selection, err := resolveSessionModel(ctx, store, turnContexts, catalogService, sessionID)
		if err != nil {
			return 0
		}
		return selection.Model.Context
	}
	agentOpts.OutputLimitForSession = func(ctx context.Context, sessionID string) int64 {
		selection, err := resolveSessionModel(ctx, store, turnContexts, catalogService, sessionID)
		if err != nil {
			return 0
		}
		return selection.Model.OutputLimit
	}
	agentOpts.CompactionPolicyForWorkspace = func(ctx context.Context, workspaceID string) agent.CompactionPolicy {
		workspace, err := store.GetWorkspace(ctx, workspaceID)
		if err != nil {
			return agent.CompactionPolicy{}
		}
		settings := configManager.Resolve(workspace.Root).Settings.Compaction
		return agent.CompactionPolicy{Auto: settings.Auto, Buffer: settings.Buffer, KeepTokens: settings.Keep.Tokens}
	}
	agentOpts.NormalizeUsage = func(ctx context.Context, workspaceID, model string, usage *provider.Usage) *protocol.UsageData {
		if catalogService == nil {
			return rawUsage(usage)
		}
		ref, err := catalog.ParseReference(model)
		if err != nil {
			return rawUsage(usage)
		}
		normalized := catalogService.NormalizeUsage(ctx, workspaceID, ref, usage)
		out := &protocol.UsageData{
			InputTokens: normalized.InputTokens, OutputTokens: normalized.OutputTokens,
			ReasoningTokens: normalized.ReasoningTokens, CacheReadTokens: normalized.CacheReadTokens,
			CacheWriteTokens: normalized.CacheWriteTokens, TotalTokens: normalized.TotalTokens,
			NonCachedInputTokens: normalized.NonCachedInputTokens,
			CostUSD:              normalized.CostUSD, Source: normalized.Source,
			ProviderID: normalized.ProviderID, ModelID: normalized.ModelID, Variant: normalized.Variant,
		}
		return out
	}
	agentOpts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
		// A prompt the server expanded from a command pins that command's
		// agent and model for this turn only.
		commandID := ""
		if turn.SourceType == state.InboxSourceCommand {
			commandID = turn.SourceID
		}
		snapshot, err := turnContexts.Resolve(ctx, contextsnapshot.ResolveRequest{
			SessionID:   turn.SessionID,
			WorkspaceID: turn.WorkspaceID,
			CommandID:   commandID,
		})
		if err != nil {
			return nil, err
		}
		for _, diagnostic := range snapshot.Diagnostics {
			logger.Debug("daemon: turn context diagnostic",
				"session", turn.SessionID, "code", diagnostic.Code, "message", diagnostic.Message)
		}
		return &agent.TurnContext{
			System:        snapshot.Prefix.Text,
			Model:         snapshot.Model,
			ContextWindow: snapshot.ContextWindow,
			OutputLimit:   snapshot.OutputLimit,
			AgentID:       snapshot.Agent.ID,
			Skills:        snapshot.ToolSkills(),
			Tools:         snapshot.Agent.Tools,
			DenyTools:     snapshot.DenyTools,
			AgentRules:    snapshot.Agent.Rules,
		}, nil
	}
	agentOpts.SubagentProfiles = func(ctx context.Context, workspaceID string) (map[string]definition.Agent, error) {
		workspace, err := store.GetWorkspace(ctx, workspaceID)
		if err != nil {
			return nil, err
		}
		resolved := configManager.Resolve(workspace.Root)
		set := definition.LoadAgents(definition.Options{
			Root:        workspace.Root,
			Settings:    resolved.Settings,
			Definitions: resolved.Settings.Definitions,
		})
		disabled := make(map[string]bool, len(resolved.Settings.Disabled))
		for _, id := range resolved.Settings.Disabled {
			disabled[id] = true
		}
		for id := range set.Agents {
			if disabled[id] {
				delete(set.Agents, id)
			}
		}
		return set.Agents, nil
	}
	agentOpts.SubagentValidateModel = func(ctx context.Context, workspaceID, raw string) (string, error) {
		ref, err := catalog.ParseReference(raw)
		if err != nil {
			return "", err
		}
		if catalogService == nil {
			return ref.String(), nil
		}
		selection, err := catalogService.Resolve(ctx, catalog.ResolveRequest{
			WorkspaceID: workspaceID,
			Override:    raw,
		})
		if err != nil {
			// Match turn model resolution when no provider sources are
			// configured: fake providers in embedded/test servers still run.
			if hasSources, sourceErr := catalogService.HasSources(ctx, workspaceID); sourceErr == nil && !hasSources {
				return ref.String(), nil
			}
			return "", err
		}
		return selection.Reference.String(), nil
	}
	agentOpts.SubagentDenied = func(_ string, agentID string, agentRules []permission.Rule) bool {
		return gate.Denied(permission.ActionSubagent, agentID, agentRules)
	}
	agentOpts.TitleContext = func(ctx context.Context, sessionID, workspaceID string) (*agent.TurnContext, error) {
		snapshot, err := turnContexts.Resolve(ctx, contextsnapshot.ResolveRequest{
			SessionID: sessionID, WorkspaceID: workspaceID, AgentID: "title",
		})
		if err != nil {
			return nil, err
		}
		return &agent.TurnContext{
			System:        snapshot.Prefix.Text,
			Model:         snapshot.Model,
			ContextWindow: snapshot.ContextWindow,
			OutputLimit:   snapshot.OutputLimit,
			AgentID:       snapshot.Agent.ID,
			Tools:         snapshot.Agent.Tools,
			DenyTools:     snapshot.DenyTools,
		}, nil
	}
	agentOpts.CancelPending = []agent.PendingCanceller{gate, questions}
	// The queue holds an edit-locked item back, so a running edit never races
	// the delivery it is rewriting.
	agentOpts.Locks = locks
	// Snapshots live beside the database. A failure to initialize the manager
	// disables snapshots with a diagnostic; it never prevents the server from
	// starting or a session from running.
	snapshots, err := snapshot.New(snapshot.Options{
		Dir:    filepath.Join(dir, "snapshots"),
		Logger: logger,
	})
	if err != nil {
		logger.Warn("daemon: snapshots unavailable", "error", err)
		snapshots = nil
	}
	agentOpts.Snapshots = snapshots
	var ownedTelemetry *telemetry.Recorder
	if agentOpts.Telemetry == nil && (opts.MetricsListen != "" || opts.TelemetrySpansFile != "") {
		var exporter telemetry.SpanExporter
		if opts.TelemetrySpansFile != "" {
			jsonlExporter, openErr := telemetry.OpenJSONLExporter(opts.TelemetrySpansFile)
			if openErr != nil {
				return nil, fmt.Errorf("daemon: open telemetry spans file: %w", openErr)
			}
			exporter = jsonlExporter
		}
		// Metrics-only mode passes Exporter=nil, which records span/metric
		// aggregates in-process without spawning a background worker goroutine.
		rec := telemetry.New(telemetry.Options{Exporter: exporter, EnableMetrics: true})
		ownedTelemetry = rec
		agentOpts.Telemetry = rec
		defer func() {
			if retErr != nil {
				rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = rec.Shutdown(rctx)
				rcancel()
			}
		}()
	}
	runtime = agent.New(store, agentOpts)
	automationDispatcher.runtime = runtime

	// Retention runs once before the listener serves and then on a bounded
	// timer: stale staging files, expired tool output, unreferenced
	// attachments and blobs, and old backups. Snapshot rows and trees are
	// never pruned by retention (OpenCode V2 parity, ADR-0021). A failure is
	// reported but never prevents startup.
	sweeper, err := retention.New(retention.Options{
		Dir: dir, Store: store, Logger: logger,
	})
	if err != nil {
		logger.Warn("daemon: retention unavailable", "error", err)
		sweeper = nil
	} else {
		sweepCtx, cancel := context.WithTimeout(ctx, retentionSweepTimeout)
		report, err := sweeper.Sweep(sweepCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("daemon: startup retention sweep", "error", err)
		} else {
			logger.Debug("daemon: startup retention sweep", "report", report)
		}
	}

	capabilities := []string{
		protocol.CapabilityAttachments,
		protocol.CapabilityJobs,
		protocol.CapabilityPTY,
		protocol.CapabilityCompaction,
		protocol.CapabilityCommands,
		protocol.CapabilitySessionFork,
		protocol.CapabilitySessionExport,
		protocol.CapabilitySessionImport,
		protocol.CapabilityPairing,
		protocol.CapabilityAutomations,
	}
	if snapshots != nil {
		capabilities = append(capabilities, protocol.CapabilitySnapshots)
	}
	if worktrees != nil {
		capabilities = append(capabilities, protocol.CapabilityWorktrees)
	}
	if credentials != nil {
		capabilities = append(capabilities, protocol.CapabilityCredentials)
	}
	capabilities = append(capabilities, protocol.CapabilityConfig, protocol.CapabilityProviders, protocol.CapabilityModels)
	if mcpManager != nil {
		capabilities = append(capabilities, protocol.CapabilityMCP)
	}
	// The relay stanza's swap re-adds the relay capability as the stanza
	// changes; the base list is everything but it.
	baseCapabilities := append([]string(nil), capabilities...)

	rootCtx, cancel := context.WithCancel(context.Background())
	if catalogService != nil {
		catalogService.Start(rootCtx)
	}

	// The listener comes before the handler, so pairing payloads carry the
	// endpoint the server will actually answer on.
	var rawListener net.Listener
	endpoint := ""
	if opts.Listen != "" {
		raw, err := net.Listen("tcp", opts.Listen)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("daemon: listen on %s: %w", opts.Listen, err)
		}
		rawListener = raw
		endpoint = endpointFor(raw.Addr())
	}

	// The pprof listener is a separate loopback-only socket, independent of
	// whether the API itself has a TCP listener. Any later Start failure must
	// close it so a failed start never leaves a debug port behind.
	var pprofListener net.Listener
	var pprofHTTPServer *http.Server
	pprofEndpoint := ""
	if opts.PProfListen != "" {
		ln, err := listenPProf(opts.PProfListen)
		if err != nil {
			cancel()
			if rawListener != nil {
				_ = rawListener.Close()
			}
			return nil, err
		}
		pprofListener = ln
		defer func() {
			if retErr != nil && pprofListener != nil {
				_ = pprofListener.Close()
			}
		}()
		pprofEndpoint = pprofHTTPEndpoint(ln.Addr())
		pprofHTTPServer = newPProfHTTPServer(rootCtx, newPProfHandler())
	}

	// The metrics listener is likewise a separate loopback-only socket, never
	// mounted on the API handler, OpenAPI, SDK, or relay (ADR-0030). It serves
	// metrics from agentOpts.Telemetry (guaranteed non-nil when MetricsListen is
	// set, either daemon-owned or caller-injected).
	var metricsListener net.Listener
	var metricsHTTPServer *http.Server
	metricsEndpoint := ""
	if opts.MetricsListen != "" {
		ln, err := listenLoopbackDebug("metrics", opts.MetricsListen)
		if err != nil {
			cancel()
			if rawListener != nil {
				_ = rawListener.Close()
			}
			return nil, err
		}
		metricsListener = ln
		defer func() {
			if retErr != nil && metricsListener != nil {
				_ = metricsListener.Close()
			}
		}()
		metricsEndpoint = pprofHTTPEndpoint(ln.Addr())
		metricsHTTPServer = newMetricsDebugHTTPServer(rootCtx, newMetricsDebugHandler(agentOpts.Telemetry))
	}

	// The relay stanza configures the server's leg to its relay: one control
	// connection plus one data tunnel, reconnecting on the documented
	// schedule and re-syncing grants on every hello. The stanza is read once
	// at startup; changing it is a restart, not a hot reload. A leg that
	// cannot start never stops the server: it serves direct meanwhile.
	var relayLeg *serverrelay.Leg
	stanza := configManager.Global().Settings.Relay
	stanzaComplete := stanza.URL != "" && stanza.RelayID != "" && stanza.Token != ""
	var relayLink *protocol.ServerLink
	if stanzaComplete {
		if opts.Listen == "" {
			logger.Warn("daemon: relay stanza configured but the server has no listener; the relay leg cannot serve")
		} else if relayLeg, err = startRelayLeg(rootCtx, relayLegOptions{
			Stanza: stanza, Listen: rawListener.Addr().String(),
			Fingerprint: identity.Fingerprint(), Store: store, Logger: logger,
		}); err != nil {
			logger.Warn("daemon: relay leg unavailable", "error", err)
		} else {
			logger.Info("daemon: relay leg started",
				"relay_id", stanza.RelayID, "url", stanza.URL)
		}
		// Pairing over the relay is the configured default; the `direct`
		// selection opts out and offers the server's own endpoint.
		if relayLeg != nil && stanza.PairLink != config.PairLinkDirect {
			relayLink = &protocol.ServerLink{
				Kind:     protocol.ServerLinkKindRelay,
				Endpoint: parseURL(stanza.URL),
			}
			relayLink.RelayId = protocol.NewOptString(stanza.RelayID)
		}
		capabilities = append(capabilities, protocol.CapabilityRelay)
	}

	// Pairing owns device enrollment. The middleware authenticates device
	// tokens through it and the handler serves the pairing routes. With a
	// relay leg running, pairing mints and maintains the relay grants.
	var grantSink pairing.GrantSink
	if relayLeg != nil {
		grantSink = relayLeg
	}
	pairingService := pairing.New(pairing.Options{
		Store:  store,
		Logger: logger,
		Grants: grantSink,
	})

	handlerInstance := NewHandler(store, newMeta(identity, capabilities), logger, runtime, gate, recovered,
		WithJobs(jobsManager), WithPTY(PTYOptions{Manager: ptyManager, SearchBinDir: searchBinDir}),
		WithQuestions(questions), WithInboxLocks(locks), WithWorktrees(worktrees),
		WithCredentials(credentials), WithConfig(configManager),
		WithAgentFiles(configManager.AgentsDir()),
		WithCommandFiles(configManager.CommandsDir()),
		WithSkillFiles(configManager.SkillsDir()),
		WithProviders(providers), WithModels(catalogService), WithCommands(CommandOptions{Contexts: turnContexts}),
		WithMCP(mcpManager), WithPairing(pairingService), WithEndpoint(endpoint), WithPublisher(publish),
		WithRelayLink(relayLink), WithHooks(hooks), WithAutomations(automationService))
	generated, err := protocol.NewServer(handlerInstance)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("daemon: build API handler: %w", err)
	}
	authenticated := token.Middleware(bodyLimit(generated), pairingService)
	// The PTY attach route authenticates with its single-use ticket, not the
	// bearer token: a WebSocket client cannot always set an Authorization
	// header. It is mounted before the token middleware on purpose. The
	// pairing routes are bounded per remote IP: minting is authenticated, and
	// the claim is the only public state-changing route.
	attach := limitIP(ptyManager.AttachHandler(), newRateLimiter(60, 10))
	pair := limitPair(authenticated, newRateLimiter(30, 10))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/ptys/attach" {
			attach.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && (r.URL.Path == pairPath || r.URL.Path == pairClaimPath) {
			pair.ServeHTTP(w, r)
			return
		}
		authenticated.ServeHTTP(w, r)
	})

	// Connect the configured MCP servers in the background: a slow or broken
	// server must not delay the listener, and a global server connects
	// automatically while a project server waits for an enable.
	go connectMCPWorkspaces(rootCtx, store, handlerInstance, logger)
	srv := &Server{
		store:            store,
		runtime:          runtime,
		config:           configManager,
		catalog:          catalogService,
		jobs:             jobsManager,
		ptys:             ptyManager,
		mcp:              mcpManager,
		token:            token,
		identity:         identity,
		handler:          handler,
		api:              handlerInstance,
		dir:              dir,
		logger:           logger,
		relayLeg:         relayLeg,
		baseCapabilities: baseCapabilities,
		pprofHTTP:        pprofHTTPServer,
		pprofEndpoint:    pprofEndpoint,
		metricsHTTP:      metricsHTTPServer,
		metricsEndpoint:  metricsEndpoint,
		ownedTelemetry:   ownedTelemetry,
		rootCtx:          rootCtx,
		cancel:           cancel,
	}
	// The relay patch endpoint swaps the leg through the server: the
	// handler holds the callback, the server holds the leg.
	handlerInstance.relaySwap = srv.swapRelay

	if rawListener != nil {
		srv.listener = tls.NewListener(rawListener, identity.ServerConfig())
		srv.endpoint = endpoint
		srv.http = &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			BaseContext: func(net.Listener) context.Context {
				return rootCtx
			},
		}

		path, err := writeDiscovery(dir, discovery{
			PID:             os.Getpid(),
			Endpoint:        srv.endpoint,
			ProtocolVersion: protocol.ProtocolVersion,
			ServerVersion:   version.Version,
			Fingerprint:     identity.Fingerprint(),
			StartedAt:       time.Now().UnixMilli(),
		})
		if err != nil {
			cancel()
			_ = srv.listener.Close()
			return nil, err
		}
		srv.discoveryPath = path
	}

	// The runtime starts before the listener serves: a request admitted in the
	// gap must never find a runtime that is not running. Listener setup has
	// already succeeded, so a failed start here cannot leave an actor behind.
	runtime.Start(rootCtx)
	// Recover pending background notifications and resume claimed turns
	// orphaned by crash or graceful shutdown before serving external
	// requests (and before automations enqueue new work).
	// state.Open already verified the single-instance lock on dir.
	if err := runtime.ResumeSuspended(rootCtx); err != nil {
		logger.Error("daemon: resume suspended execution claims", "error", err)
	}
	automationService.Start(rootCtx)
	// The startup sweep already ran; the timer repeats it.
	if sweeper != nil {
		go sweepRetention(rootCtx, sweeper, logger)
	}

	if srv.http != nil {
		go func() {
			err := srv.http.Serve(srv.listener)
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				logger.Error("daemon: serve stopped", "error", err)
			}
		}()
	}
	if srv.pprofHTTP != nil && pprofListener != nil {
		go func(ln net.Listener) {
			err := srv.pprofHTTP.Serve(ln)
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				logger.Error("daemon: pprof serve stopped", "error", err)
			}
		}(pprofListener)
		logger.Info("daemon: pprof listening", "endpoint", srv.pprofEndpoint)
	}
	if srv.metricsHTTP != nil && metricsListener != nil {
		go func(ln net.Listener) {
			err := srv.metricsHTTP.Serve(ln)
			if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				logger.Error("daemon: metrics serve stopped", "error", err)
			}
		}(metricsListener)
		logger.Info("daemon: metrics listening", "endpoint", srv.metricsEndpoint)
	}

	logger.Info("artemisd started",
		"version", version.Version,
		"state_dir", dir,
		"endpoint", srv.endpoint,
		"fingerprint", identity.Fingerprint(),
	)
	return srv, nil
}

// Handler returns the authenticated HTTP API. Health, metadata, and the
// pairing-code claim are public; every other path requires the local token or
// a paired device's token.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Runtime returns the session runtime owning active executions; the standalone
// binary uses it to pause admission atomically during an idle self-update.
func (s *Server) Runtime() *agent.Runtime {
	return s.runtime
}

// Endpoint returns the HTTPS base URL, or an empty string when the server has
// no listener.
func (s *Server) Endpoint() string {
	return s.endpoint
}

// PProfEndpoint returns the HTTP base URL of the loopback-only pprof debug
// listener, or an empty string when pprof is disabled (ADR-0019). It serves
// standard net/http/pprof endpoints on its own listener, separate from the
// API handler and bearer authentication.
func (s *Server) PProfEndpoint() string {
	if s == nil {
		return ""
	}
	return s.pprofEndpoint
}

// MetricsEndpoint returns the HTTP base URL of the loopback-only Prometheus
// listener, or an empty string when metrics are disabled (ADR-0030). Only
// GET /metrics is served on it; it is never on Server.Handler() or OpenAPI.
func (s *Server) MetricsEndpoint() string {
	if s == nil {
		return ""
	}
	return s.metricsEndpoint
}

// Fingerprint returns the canonical TLS certificate fingerprint.
func (s *Server) Fingerprint() string {
	return s.identity.Fingerprint()
}

// LocalToken returns the local bearer token. It is for the embedding facade,
// which builds an authenticated client; it must never be logged or exposed
// over the wire.
func (s *Server) LocalToken() string {
	return s.token.Value()
}

// Shutdown stops serving, flushes the database, and releases the state lock.
// It is idempotent and bounded by ctx or 10 seconds, whichever is shorter.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.shutdownOnce.Do(func() {
		shutdownCtx := ctx
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > shutdownTimeout {
			var cancel context.CancelFunc
			shutdownCtx, cancel = context.WithTimeout(ctx, shutdownTimeout)
			defer cancel()
		}

		var errs []error
		// A shutdown is no longer an instance to attach to. Withdraw the
		// discovery file — the only pointer a supervisor trusts — and fail
		// health before the drain begins, so a relaunch racing this shutdown
		// spawns its own child instead of adopting this one. The endpoint
		// keeps answering while the runtime and jobs finish.
		if s.api != nil {
			s.api.SetDraining()
		}
		if s.discoveryPath != "" {
			if err := os.Remove(s.discoveryPath); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("daemon: remove discovery file: %w", err))
			}
		}
		// The relay leg goes first: it stops pulling grants and dials while
		// the store is still open, and its connections close at once.
		if s.relayLeg != nil {
			errs = append(errs, s.relayLeg.Close())
		}
		// Stop admission and interrupt open executions first, while the state
		// store is still open, so each one can flush its terminal events.
		if s.runtime != nil {
			errs = append(errs, s.runtime.Shutdown(shutdownCtx))
		}
		// Flush daemon-owned telemetry after runtime shutdown (so final
		// execution terminal spans are exported) but before closing the store.
		// Telemetry exporter faults never fail daemon shutdown (ADR-0030).
		if s.ownedTelemetry != nil {
			if err := s.ownedTelemetry.Shutdown(shutdownCtx); err != nil {
				s.logger.Warn("daemon: telemetry flush incomplete at shutdown", "error", err)
			}
		}
		// Terminal and job registries are memory-only; close terminal sockets
		// with 1012 and end job process groups before the database closes
		// (persisted background notification markers stay for next boot).
		if s.ptys != nil {
			errs = append(errs, s.ptys.Shutdown(shutdownCtx))
		}
		if s.jobs != nil {
			errs = append(errs, s.jobs.Shutdown(shutdownCtx))
		}
		if s.mcp != nil {
			s.mcp.Close()
		}
		if s.config != nil {
			s.config.Close()
		}
		if s.catalog != nil {
			s.catalog.Close()
		}
		// Then end long-lived streams so the HTTP server can drain.
		s.cancel()

		// pprof shares rootCtx as its BaseContext, so in-flight CPU/trace
		// profiles already saw cancellation and its listener drains at once.
		if s.pprofHTTP != nil {
			if err := s.pprofHTTP.Shutdown(shutdownCtx); err != nil {
				_ = s.pprofHTTP.Close()
				errs = append(errs, fmt.Errorf("daemon: pprof shutdown: %w", err))
			}
		}
		if s.metricsHTTP != nil {
			if err := s.metricsHTTP.Shutdown(shutdownCtx); err != nil {
				_ = s.metricsHTTP.Close()
				s.logger.Warn("daemon: metrics listener drain incomplete", "error", err)
			}
		}
		if s.http != nil {
			if err := s.http.Shutdown(shutdownCtx); err != nil {
				_ = s.http.Close()
				errs = append(errs, fmt.Errorf("daemon: graceful shutdown: %w", err))
			}
		}
		if s.store != nil {
			errs = append(errs, s.store.CloseContext(shutdownCtx))
		}
		s.shutdownErr = errors.Join(errs...)
		if s.shutdownErr == nil {
			s.logger.Info("artemisd stopped", "state_dir", s.dir)
		} else {
			s.logger.Error("artemisd stopped with errors", "error", s.shutdownErr)
		}
	})
	return s.shutdownErr
}

func listenHosts(listen string) []string {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return nil
	}
	return []string{host}
}

func endpointFor(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return "https://" + addr.String()
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "https://" + net.JoinHostPort(host, port)
}

type discovery struct {
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	ProtocolVersion string `json:"protocolVersion"`
	ServerVersion   string `json:"serverVersion"`
	Fingerprint     string `json:"fingerprint"`
	StartedAt       int64  `json:"startedAt"`
}

func writeDiscovery(dir string, d discovery) (string, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return "", fmt.Errorf("daemon: encode discovery file: %w", err)
	}
	path := filepath.Join(dir, discoveryFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, state.FileMode); err != nil {
		return "", fmt.Errorf("daemon: write discovery file: %w", err)
	}
	if runtime.GOOS == "windows" {
		// Windows rename does not replace an existing file.
		_ = os.Remove(path)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("daemon: publish discovery file: %w", err)
	}
	if err := os.Chmod(path, state.FileMode); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("daemon: secure discovery file: %w", err)
	}
	return path, nil
}

// jobCompletionText is the session inbox note a finished job leaves. The
// bounded tail rides inside a <shell> block, as the core-tool contract
// specifies; the full log is the job's output file in the tool-output root.
func jobCompletionText(job jobs.Completion) string {
	var text strings.Builder
	fmt.Fprintf(&text, "<shell id=\"%s\" state=\"%s\" command=\"%s\">\n",
		escapeAttr(job.ID), escapeAttr(string(job.Status)), escapeAttr(job.Command))
	if output := job.Tail; output != "" {
		text.WriteString(output)
		if !strings.HasSuffix(output, "\n") {
			text.WriteString("\n")
		}
	}
	switch {
	case job.TimedOut:
		text.WriteString("Timed out.\n")
	case job.Signal != "":
		fmt.Fprintf(&text, "Killed by %s\n", job.Signal)
	case job.ExitCode != nil:
		fmt.Fprintf(&text, "Exited with code %d\n", *job.ExitCode)
	}
	text.WriteString("</shell>\n")
	return text.String()
}

// escapeAttr escapes a value for a double-quoted attribute in the completion
// note.
func escapeAttr(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"\"", "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(value)
}

// applyAgentLimitSettings maps configured subagent limits into agent options
// without overwriting explicit caller-injected agent options.
// applyHarnessAgentSettings maps global harness settings into agent.Options
// without overwriting explicit caller-injected harness options. maxRetries: 0
// in config explicitly disables retries (agent.Options uses -1 sentinel so 0
// retains its default-meaning for direct Go callers).
func applyHarnessAgentSettings(opts agent.Options, h config.HarnessSettings) agent.Options {
	dst := opts.Harness
	if dst.RepeatGuard == nil {
		dst.RepeatGuard = h.RepeatGuard
	}
	if dst.NoActionGuard == nil {
		dst.NoActionGuard = h.NoActionGuard
	}
	if dst.VerifyEditGuard == nil {
		dst.VerifyEditGuard = h.VerifyEditGuard
	}
	if !dst.StreamLoopGuard && h.StreamLoopGuard != nil {
		dst.StreamLoopGuard = *h.StreamLoopGuard
	}
	if dst.MaxSteps <= 0 && h.MaxSteps > 0 {
		dst.MaxSteps = h.MaxSteps
	}
	if dst.AnomalyWarningBudget <= 0 && h.AnomalyWarningBudget > 0 {
		dst.AnomalyWarningBudget = h.AnomalyWarningBudget
	}
	if dst.MaxVerifyNudges <= 0 && h.MaxVerifyNudges > 0 {
		dst.MaxVerifyNudges = h.MaxVerifyNudges
	}
	if dst.MaxStopHookContinuations <= 0 && h.MaxStopHookContinuations > 0 {
		dst.MaxStopHookContinuations = h.MaxStopHookContinuations
	}
	if len(dst.StopHooks) == 0 && len(h.StopHooks) > 0 {
		converted := make([]agent.StopHookCommand, 0, len(h.StopHooks))
		for _, sh := range h.StopHooks {
			converted = append(converted, agent.StopHookCommand{
				Command:   append([]string(nil), sh.Command...),
				TimeoutMs: sh.TimeoutMs,
			})
		}
		dst.StopHooks = converted
	}
	opts.Harness = dst

	if h.MaxRetries != nil && opts.MaxRetries == 0 {
		if *h.MaxRetries <= 0 {
			opts.MaxRetries = -1
		} else {
			opts.MaxRetries = *h.MaxRetries
		}
	}
	return opts
}

func applyAgentLimitSettings(opts agent.Options, settings config.Settings) agent.Options {
	if opts.MaxSubagentDepth <= 0 {
		opts.MaxSubagentDepth = settings.Limits.SubagentDepth
	}
	if opts.MaxSubagentFanOut <= 0 {
		opts.MaxSubagentFanOut = settings.Limits.SubagentFanOut
	}
	// InboxLimit only treats <0 as explicit disable in agent.Options, so map
	// config inbox when caller left InboxLimit==0. ExecutionsProvider <0 is
	// explicit Go opt-out of the limiter; map positive config limit when ==0.
	if opts.InboxLimit == 0 && settings.Limits.Inbox > 0 {
		opts.InboxLimit = settings.Limits.Inbox
	}
	if opts.ExecutionsProvider == 0 && settings.Limits.ExecutionsProvider > 0 {
		opts.ExecutionsProvider = settings.Limits.ExecutionsProvider
	}
	return opts
}

// applyJobsLimitSettings maps config limits.jobsSession/jobsGlobal into jobs
// limits without overwriting explicit daemon.Options.Jobs injections.
func applyJobsLimitSettings(lim jobs.Limits, s config.Limits) jobs.Limits {
	if lim.ActivePerSession <= 0 && s.JobsSession > 0 {
		lim.ActivePerSession = s.JobsSession
	}
	if lim.ActiveGlobal <= 0 && s.JobsGlobal > 0 {
		lim.ActiveGlobal = s.JobsGlobal
	}
	return lim
}

// applyPTyLimitSettings maps config limits.ptysWorkspace/ptysGlobal into PTY
// limits without overwriting explicit daemon.Options.PTY injections.
func applyPTyLimitSettings(lim pty.Limits, s config.Limits) pty.Limits {
	if lim.PerWorkspace <= 0 && s.PTYsWorkspace > 0 {
		lim.PerWorkspace = s.PTYsWorkspace
	}
	if lim.Global <= 0 && s.PTYsGlobal > 0 {
		lim.Global = s.PTYsGlobal
	}
	return lim
}

// applyProviderLimitWorkspaceResolver attaches the per-workspace effective
// executionsProvider resolver using cached/once-resolved config settings (no
// per-attempt file parse) and clamping to the global cap so project config can
// only tighten, never raise (ADR-0002, ADR-0036).
func applyProviderLimitWorkspaceResolver(opts agent.Options, store *state.Store, manager *config.Manager) agent.Options {
	if opts.ExecutionsProvider <= 0 || opts.ExecutionsProviderForWorkspace != nil || manager == nil || store == nil {
		return opts
	}
	globalCap := opts.ExecutionsProvider
	opts.ExecutionsProviderForWorkspace = func(ctx context.Context, workspaceID string) int {
		if workspaceID == "" {
			return globalCap
		}
		ws, err := store.GetWorkspace(ctx, workspaceID)
		if err != nil || ws == nil || ws.Root == "" {
			return globalCap
		}
		v := manager.CachedOrResolveSettings(ws.Root).Limits.ExecutionsProvider
		if v <= 0 || v > globalCap {
			return globalCap
		}
		return v
	}
	return opts
}
