package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// Headless exit codes: 0 means the agent turn succeeded, 1 means the turn ran
// and ended failed/interrupted or the run transport failed after startup, and
// 2 means invalid flags or a server/bootstrap error before the turn started.
const (
	headlessExitTurnFailed = 1
	headlessExitUsage      = 2
)

// nonInteractiveQuestionNote is carried on a dismissed question reply so the
// tool call fails as question_dismissed and the model keeps working instead of
// treating the dismissal as a user decline that interrupts the step.
const nonInteractiveQuestionNote = "This is a non-interactive run with no human operator. Proceed using your best judgment without asking questions."

type headlessOptions struct {
	workdir    string
	prompt     string
	promptFile string
	model      string
	config     string
	configHome string
	stateDir   string
	keepState  bool
	jsonOut    bool
	logLevel   string
}

type headlessReport struct {
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason,omitempty"`
	Code       string `json:"code,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Error      string `json:"error,omitempty"`
	Text       string `json:"text,omitempty"`
	SessionID  string `json:"sessionID"`
	Model      string `json:"model,omitempty"`
	DurationMS int64  `json:"durationMs"`

	// Phase 1 additive runtime observability fields (ADR-0030). Legacy fields
	// above keep their original names and meanings (Model stays the --model
	// flag; DurationMS stays wall time including daemon startup). Counts and
	// Timing are always emitted so scripts can compute identities directly.
	ExecutionID             string              `json:"executionID,omitempty"`
	ResolvedModel           string              `json:"resolvedModel,omitempty"`
	Steps                   int                 `json:"steps"`
	ModelCalls              int                 `json:"modelCalls"`
	ModelAttempts           int                 `json:"modelAttempts"`
	Compactions             int                 `json:"compactions"`
	CompactionModelAttempts int                 `json:"compactionModelAttempts"`
	ToolCalls               int                 `json:"toolCalls"`
	ToolFailures            int                 `json:"toolFailures"`
	Retries                 int                 `json:"retries"`
	Continuations           int                 `json:"continuations"`
	RepetitionResends       int                 `json:"repetitionResends"`
	OverflowCompactions     int                 `json:"overflowCompactions"`
	Usage                   *protocol.UsageData `json:"usage,omitempty"`
	CostUSD                 string              `json:"costUSD,omitempty"`
	// TraceFound is false when the execution root span could not be observed
	// within the post-run deadline: model-call/attempt/retry counters derived
	// from spans are then 0 and MUST NOT be read as "zero model activity", and
	// Timing falls back to durable event timestamps in UnaccountedMS. Durable
	// Steps/ToolCalls/ToolFailures/Usage fields remain valid.
	TraceFound bool           `json:"traceFound"`
	Timing     headlessTiming `json:"timing"`
}

// runHeadless implements `artemisd run`: an in-process daemon driven over an
// in-memory transport that executes one prompt turn in --workdir without a
// listener or a GUI. Runtime permission rules allow all actions and a policy
// hard-denies the interactive question tool; a watchdog also auto-replies to
// any residual pending requests so a non-interactive turn never blocks on an
// approval dialog.
func runHeadless(args []string) int {
	flags := flag.NewFlagSet("artemisd run", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	var opts headlessOptions
	flags.StringVar(&opts.workdir, "workdir", "", "workspace root directory (default: current working directory)")
	flags.StringVar(&opts.prompt, "prompt", "", "prompt text to run (mutually exclusive with --prompt-file)")
	flags.StringVar(&opts.promptFile, "prompt-file", "", "file containing the prompt text (mutually exclusive with --prompt)")
	flags.StringVar(&opts.model, "model", "", "model reference provider/model[#variant] (default: configured model)")
	flags.StringVar(&opts.config, "config", "", "explicit high-precedence configuration JSONC file")
	flags.StringVar(&opts.configHome, "config-home", "", "global config home directory (default: isolated directory under state dir)")
	flags.StringVar(&opts.stateDir, "state-dir", "", "state directory (default: temporary directory removed on exit)")
	flags.BoolVar(&opts.keepState, "keep-state", false, "keep an auto-created temporary state directory after exit")
	flags.BoolVar(&opts.jsonOut, "json", false, "print a structured JSON result to stdout instead of the assistant text")
	flags.StringVar(&opts.logLevel, "log-level", "warn", "server log level written to stderr (debug, info, warn, error)")
	if err := flags.Parse(args); err != nil {
		return headlessExitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "artemisd run: unexpected arguments %v\n", flags.Args())
		return headlessExitUsage
	}
	if (opts.prompt == "") == (opts.promptFile == "") {
		fmt.Fprintln(os.Stderr, "artemisd run: exactly one of --prompt or --prompt-file is required")
		return headlessExitUsage
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(opts.logLevel)); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: invalid --log-level %q: %v\n", opts.logLevel, err)
		return headlessExitUsage
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	prompt := opts.prompt
	if opts.promptFile != "" {
		data, err := os.ReadFile(opts.promptFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: read prompt file: %v\n", err)
			return headlessExitUsage
		}
		prompt = string(data)
	}
	if strings.TrimSpace(prompt) == "" {
		fmt.Fprintln(os.Stderr, "artemisd run: prompt must not be empty")
		return headlessExitUsage
	}

	workdir := opts.workdir
	if workdir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: get working directory: %v\n", err)
			return headlessExitUsage
		}
		workdir = cwd
	}
	absWorkdir, err := filepath.Abs(workdir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: resolve workdir: %v\n", err)
		return headlessExitUsage
	}
	if info, err := os.Stat(absWorkdir); err != nil || !info.IsDir() {
		fmt.Fprintf(os.Stderr, "artemisd run: workdir %q is not an existing directory\n", absWorkdir)
		return headlessExitUsage
	}

	stateDir := opts.stateDir
	removeState := false
	if stateDir == "" {
		dir, err := os.MkdirTemp("", "artemis-headless-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: create temporary state dir: %v\n", err)
			return headlessExitTurnFailed
		}
		stateDir = dir
		removeState = !opts.keepState
	}
	if removeState {
		defer func() { _ = os.RemoveAll(stateDir) }()
	}

	configHome := opts.configHome
	if configHome == "" {
		configHome = filepath.Join(stateDir, "config-home")
	}
	homeDir := filepath.Join(stateDir, "home")
	for _, dir := range []string{configHome, homeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: create config/home dir %q: %v\n", dir, err)
			return headlessExitUsage
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Synchronous in-process span collector feeds the additive --json report.
	// Registered before daemon.Start's cleanup defer so LIFO shuts down the
	// daemon (finishing actor traces) before closing the recorder.
	spanCollector := newHeadlessSpanCollector()
	traceRec := telemetry.New(telemetry.Options{SpanHandler: spanCollector.add})
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = traceRec.Shutdown(shutCtx)
	}()

	start := time.Now()
	d, err := daemon.Start(ctx, daemon.Options{
		StateDir:           stateDir,
		ConfigPath:         opts.config,
		ConfigHome:         configHome,
		Home:               homeDir,
		DisableConfigWatch: true,
		Listen:             "",
		Logger:             logger,
		Agent:              agent.Options{Telemetry: traceRec, SuppressMemoryExtraction: true},
		Permissions: permission.Config{
			Global: []permission.Rule{
				{Action: permission.ActionAll, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal},
			},
			Policies: []permission.Policy{
				{Action: permission.PolicyActionToolUse, Resource: permission.ActionQuestion, Effect: permission.Deny},
			},
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: start daemon: %v\n", err)
		return headlessExitTurnFailed
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := d.Shutdown(shutdownCtx); err != nil {
			logger.Warn("artemisd run: daemon shutdown", "error", err)
		}
	}()

	transport := clientkit.NewHandlerTransport(d.Handler())
	defer func() { _ = transport.Close() }()

	client, err := sdk.NewClient(sdk.Config{
		Endpoint:  "http://artemis.in-process",
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: create client: %v\n", err)
		return headlessExitTurnFailed
	}
	defer func() { _ = client.Close() }()

	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: connect client: %v\n", err)
		return headlessExitTurnFailed
	}

	ws, err := ensureHeadlessWorkspace(ctx, client, absWorkdir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: register workspace: %v\n", err)
		return headlessExitTurnFailed
	}
	sess, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: ws.ID, Title: "artemisd run"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd run: create session: %v\n", err)
		return headlessExitTurnFailed
	}
	if opts.model != "" {
		if _, err := client.SetSessionModel(ctx, sess.ID, opts.model); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: set session model %q: %v\n", opts.model, err)
			return headlessExitUsage
		}
	}

	watchDone := make(chan struct{})
	defer close(watchDone)
	go runPermissionWatchdog(ctx, client, sess.ID, watchDone, logger)

	beforeWatermark := int64(0)
	if syncBefore, syncErr := client.SessionSync(ctx, sess.ID); syncErr == nil {
		beforeWatermark = syncBefore.Watermark
	}
	res, runErr := client.Run(ctx, sess.ID, prompt, sdk.RunOptions{})
	durationMS := time.Since(start).Milliseconds()

	report := headlessReport{
		SessionID:  string(sess.ID),
		Model:      opts.model,
		DurationMS: durationMS,
	}
	exitCode := 0
	if runErr != nil {
		report.Error = runErr.Error()
		exitCode = headlessExitTurnFailed
	} else {
		report.Outcome = string(res.Outcome)
		report.Reason = string(res.Reason)
		report.Code = res.Code
		report.Detail = res.Detail
		if res.Message != nil {
			report.Text = res.Message.Text
		}
		if res.Outcome != sdk.RunSucceeded {
			exitCode = headlessExitTurnFailed
		}
	}
	populateHeadlessReport(ctx, client, sess.ID, beforeWatermark, &report, spanCollector, logger)

	if opts.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: encode report: %v\n", err)
			return headlessExitTurnFailed
		}
	} else if report.Text != "" {
		if _, err := io.WriteString(os.Stdout, report.Text+"\n"); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd run: write output: %v\n", err)
			return headlessExitTurnFailed
		}
	}
	fmt.Fprintf(os.Stderr, "artemisd run: session=%s outcome=%s exit=%d duration_ms=%d\n",
		sess.ID, report.Outcome, exitCode, durationMS)
	return exitCode
}

func ensureHeadlessWorkspace(ctx context.Context, client *sdk.Client, root string) (*protocol.Workspace, error) {
	ws, err := client.CreateWorkspace(ctx, root)
	if err == nil {
		return ws, nil
	}
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "workspace_exists" {
		return nil, err
	}
	resolved, _ := filepath.EvalSymlinks(root)
	cursor := ""
	for {
		page, err := client.ListWorkspaces(ctx, sdk.ListWorkspacesRequest{Cursor: cursor, Limit: 200})
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if item.Root == root || (resolved != "" && item.Root == resolved) {
				w := item
				return &w, nil
			}
		}
		cursor = page.NextCursor.Or("")
		if cursor == "" {
			return nil, err
		}
	}
}

// runPermissionWatchdog auto-answers pending permission asks and question asks
// on sessionID until done closes or ctx is cancelled. It is a safety net behind
// the daemon permission rules and policy for non-interactive benchmark runs.
func runPermissionWatchdog(ctx context.Context, client *sdk.Client, sessionID protocol.ID, done <-chan struct{}, logger *slog.Logger) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	sweep := func() {
		perms, err := client.PendingPermissions(ctx, sessionID)
		if err == nil {
			for _, p := range perms {
				if _, err := client.ReplyPermission(ctx, sessionID, p.ID, sdk.PermissionReply{
					Decision: protocol.PermissionDecisionOnce,
				}); err != nil {
					var apiErr *sdk.APIError
					if !errors.As(err, &apiErr) || apiErr.Code != "already_replied" {
						logger.Debug("headless: reply permission", "error", err)
					}
				}
			}
		}
		questions, err := client.PendingQuestions(ctx, sessionID)
		if err == nil {
			for _, q := range questions {
				if _, err := client.ReplyQuestion(ctx, sessionID, q.ID, sdk.QuestionAnswer{
					Dismissed: true,
					Message:   nonInteractiveQuestionNote,
				}); err != nil {
					logger.Debug("headless: reply question", "error", err)
				}
			}
		}
	}
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}
