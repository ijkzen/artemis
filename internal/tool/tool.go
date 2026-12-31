// Package tool is the server-side tool runtime: the tool contract, the
// built-in tools, and the per-call execution path that runs a tool only after
// the permission gate allows it.
package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

// Call is one model-emitted tool call.
type Call struct {
	// ID is the server-assigned call_ identifier.
	ID string
	// ProviderID is the provider's own call ID, used only for replay.
	ProviderID string
	// Name is the tool name the model used.
	Name string
	// Input is the raw JSON input.
	Input json.RawMessage
}

// Stage is one permission request in a call. OpenCode authorizes external
// directories and the tool action with separate permission.assert calls, so a
// call can ask more than once.
type Stage struct {
	// Checks are the permission checks this stage needs.
	Checks []permission.Check
	// Required marks an ask that rules and saved rules cannot satisfy.
	Required bool
	// IncludeAll reports every check in the approval request, not only the
	// asking ones. OpenCode's shell request carries all parsed commands.
	IncludeAll bool
	// Metadata is tool-specific opaque JSON for the approval sheet.
	Metadata json.RawMessage
}

// Plan is a validated call before its permission decision. Prepare must not
// have a side effect beyond resolving the input.
type Plan struct {
	// Checks are the permission checks the call needs.
	Checks []permission.Check
	// Required marks an ask that rules and saved rules cannot satisfy.
	Required bool
	// Message is an optional tool-supplied hint for the approval sheet.
	Message string
	// Metadata is tool-specific opaque JSON for the approval sheet.
	Metadata json.RawMessage
	// Stages authorizes in order, one request per stage. When non-empty it
	// replaces Checks, Required, and Metadata.
	Stages []Stage
	// Run performs the side effect. It runs only after every check allows.
	Run func(ctx context.Context) (*Result, error)
}

// Result is one successful tool result. Output carries the optional
// structured JSON result validated against OutputSchema; an empty Output
// means the result has no structured output.
type Result struct {
	Content  []protocol.ToolContentPart
	Metadata json.RawMessage
	Output   json.RawMessage
}

// Error is a typed tool failure. Type is the model-facing failure code; the
// content the model reads is Message.
type Error struct {
	Type     string
	Message  string
	Metadata json.RawMessage
}

func (e *Error) Error() string {
	return e.Type + ": " + e.Message
}

// ErrControlInterrupt identifies a user decision that stops the current step
// and turn rather than becoming model-facing feedback (OpenCode V2's
// Permission.DeclinedError and QuestionTool.CancelledError).
var ErrControlInterrupt = errors.New("tool: user control interrupt")

// Failure is the terminal outcome of a failed call.
type Failure struct {
	Type     string
	Message  string
	Content  []protocol.ToolContentPart
	Metadata json.RawMessage
	// Control is non-nil when the failure is a control interrupt
	// (errors.Is(Control, ErrControlInterrupt)) instead of model feedback.
	Control error
}

type controlInterruptError struct {
	message string
}

func (e *controlInterruptError) Error() string { return e.message }

func (e *controlInterruptError) Unwrap() error { return ErrControlInterrupt }

// Tool is one model-visible tool.
type Tool interface {
	Name() string
	Description() string
	InputSchema() json.RawMessage
	// Prepare validates input and resolves everything the permission gate
	// needs. Any error is reported to the model as invalid_tool_input unless
	// it is a typed *Error.
	Prepare(input json.RawMessage, env *Env) (*Plan, error)
}

// ReadOnlyTool is an explicit capability opt-in for built-in tools that are
// pure read-only and idempotent (no external mutation side effects). Custom
// tools with the same display Name do NOT satisfy it unless they implement
// ReadOnly explicitly, and MCP/shell/edit/write tools intentionally do not.
// Used by committed-result recovery to decide whether already-settled results
// can safely resume the model stream without re-running tools (P1-3).
type ReadOnlyTool interface {
	ReadOnly() bool
}

// ContextPreparer is an optional Tool extension for validation that needs the
// call's context, such as resolving the selected subagent profile before the
// permission gate runs.
type ContextPreparer interface {
	PrepareContext(ctx context.Context, input json.RawMessage, env *Env) (*Plan, error)
}

// OutputSchemaProvider is an optional Tool extension declaring a non-empty
// JSON Schema for Result.Output. A tool that declares it must return Output;
// a tool that does not declare it must not return Output.
type OutputSchemaProvider interface {
	OutputSchema() json.RawMessage
}

// ProgressUpdate is one live progress report from a running tool call. Tools
// set Phase, Delta, and Metadata; the runtime stamps ToolCallID, Tool, and
// MessageID from the executing call, overriding any caller-supplied values.
type ProgressUpdate struct {
	ToolCallID string
	Tool       string
	MessageID  string
	// Phase is "output" for text deltas or "status" for structured status
	// updates; empty defaults from whether Delta is set.
	Phase    string
	Delta    string
	Metadata map[string]any
}

// DefaultAgentID is the built-in primary agent profile, also used when a
// session has not selected a profile explicitly.
const DefaultAgentID = protocol.DefaultAgentID

// Env is the per-session context a tool runs in.
type Env struct {
	SessionID   string
	WorkspaceID string
	// CallID is the server-assigned call_ ID of the call being executed.
	CallID string
	// MessageID is the assistant message that emitted the call. A question
	// request names it.
	MessageID string
	Jail      *pathjail.Jail
	// Locks serializes write, edit, and patch per canonical path.
	Locks *PathLocks
	// Attachments stores media a tool produces, such as an image or PDF read.
	Attachments AttachmentStore
	// ToolOutputDir is the state directory's tool-output root. A result that
	// exceeds the inline cap is spilled here; empty disables spilling.
	ToolOutputDir string
	// SearchBinDir holds the pinned ripgrep and is prepended to the shell
	// PATH; glob and grep exec its rg directly. Empty means this build has
	// no bundled search binary.
	SearchBinDir string
	// ShellPath overrides shell discovery. Empty discovers bash then sh.
	ShellPath string
	// ShellDefaultTimeoutMs is the foreground default timeout in ms (<=0 uses 120000).
	ShellDefaultTimeoutMs int64
	// ShellMaxTimeoutMs caps shell timeouts in ms (<=0 uses 600000).
	ShellMaxTimeoutMs int64
	// ToolOutputMaxLines caps inline tool result lines (<=0 uses 2000).
	ToolOutputMaxLines int64
	// ToolOutputMaxBytes caps inline tool result bytes (<=0 uses 51200).
	ToolOutputMaxBytes int64
	// EditPrefixStrip enables auto-stripping read "<n>: " line prefixes from
	// oldString as a fallback matcher when exact/typography/line miss.
	// nil uses the default (enabled); explicit false disables it.
	EditPrefixStrip *bool
	// EditLineTrimmed enables the conservative unique-only line-trimmed
	// fallback matcher (default false; replaceAll never uses it).
	EditLineTrimmed bool
	// Jobs starts background shell runs. Nil makes a background call fail.
	Jobs JobStarter
	// Questions asks the user and blocks. Nil makes a question call fail
	// closed.
	Questions QuestionAsker
	// Todos owns the session todo list. Nil makes a todo call fail closed.
	Todos TodoStore
	// Subagents starts child sessions. Nil makes a subagent call fail closed.
	Subagents SubagentStarter
	// Skills resolves and activates the session's permitted skills. Nil makes
	// a skill call fail closed.
	Skills SkillStore
	// AgentID is the running agent profile, exported as ARTEMIS_AGENT and
	// matched against permission rules. Empty means the built-in build profile.
	AgentID string
	// AgentRules is the profile's agent-layer permission rules, which ride the
	// permission request so the plan profile's `shell * ask` gates a plan
	// session. Nil keeps the server-wide configuration's agent layer alone.
	AgentRules []permission.Rule
	// Model is the session's selected model ID, which a scheduled task created
	// from the session inherits.
	Model string
	// AutomationID is the scheduled automation whose run this turn is
	// executing. It is empty for ordinary turns; CronPauseSelf requires it.
	AutomationID string
	// AutomationTurn marks the turn as a scheduled run even when its source
	// carries no usable automation ID; mutation tools reject it.
	AutomationTurn bool
	// Automations is the scheduled-task service the Cron tools call. Nil makes
	// those tools fail closed.
	Automations AutomationService
	// Hooks receives tool and shell hook events. Nil runs no hooks; the
	// runtime fills it from Options.Hooks.
	Hooks *hook.Registry
	// InstructionLoader injects nearby AGENTS.md files discovered after a
	// successful internal read. Nil skips lazy instruction injection; it is
	// never called for failed or external reads. Loader errors never fail
	// the read.
	InstructionLoader InstructionLoader
	// Progress publishes live, transient progress for the running call. The
	// runtime wraps it per call: ToolCallID, Tool, and MessageID are stamped
	// by the runtime, and calls after Execute returns or after ctx is
	// cancelled are dropped. Safe to call concurrently from a tool.
	Progress func(update ProgressUpdate)
	// MemoryRoots lists the server-managed persistent memory root directories
	// trusted for this session. Empty disables all memory file gates.
	MemoryRoots []string
	// MemoryStore shares per-root index locks and caches across sessions and
	// background extraction. Nil uses the package default store.
	MemoryStore *memory.Store
}

// InstructionLoader loads and injects instruction files after a successful
// read. Implementations own per-session in-flight claims and durable
// deduplication; concurrent calls from one Step's parallel reads are safe.
type InstructionLoader interface {
	LoadInstructions(ctx context.Context, sessionID string, paths []string) error
}

// Attachment reference owners.
const (
	// AttachmentRefToolCall binds a produced attachment to its tool call.
	AttachmentRefToolCall = "tool_call"
)

// AttachmentInput is one attachment a tool produces. The server classifies
// the bytes; the tool supplies only the display name and the owning call.
type AttachmentInput struct {
	SessionID string
	Filename  string
	Reader    io.Reader
	RefType   string
	RefID     string
}

// Attachment is the stored metadata a tool reports back.
type Attachment struct {
	ID       string
	Filename string
	MIME     string
	Kind     string
	Size     int64
	SHA256   string
}

// JobStarter starts a background shell job. *jobs.Manager satisfies it.
type JobStarter interface {
	Start(req jobs.StartRequest) (*jobs.Snapshot, error)
}

// ForegroundJobManager is an optional extension of JobStarter that runs a
// foreground shell under the job manager's process and log lifecycle so a
// session background control can hand it off without restarting it. The shell
// tool uses it when Env.Jobs implements it, and falls back to its direct
// foreground runner otherwise.
type ForegroundJobManager interface {
	StartForeground(req jobs.StartRequest) (*jobs.Snapshot, error)
	Block(ctx context.Context, sessionID, jobID string) (snap *jobs.Snapshot, backgrounded bool, err error)
}

// AttachmentStore stores media a tool produces. The composition root backs it
// with the content-addressed attachment store; a nil store makes media reads
// fail closed.
type AttachmentStore interface {
	StoreAttachment(ctx context.Context, in AttachmentInput) (*Attachment, error)
}

// Authorizer is the permission gate the runtime consults. *permission.Gate
// satisfies it.
type Authorizer interface {
	Authorize(ctx context.Context, req permission.Request) error
}

// DynamicTools supplies the workspace-scoped tool set that is not static: the
// MCP client's tools and resource tools. It is asked per workspace, so a
// server that becomes ready or failed changes the advertised set without a
// restart. A nil provider advertises only the static tools.
type DynamicTools interface {
	// Tools returns the workspace's extra tools. They are advertised alongside
	// the built-ins and dispatched through the same permission path.
	Tools(workspaceID string) []Tool
}

// Options configures a runtime.
type Options struct {
	// Gate decides every call. A nil gate fails every call closed; there is
	// no auto-approve path.
	Gate Authorizer
	// Logger receives internal failures. Nil means slog.Default.
	Logger *slog.Logger
	// Tools are the available tools. Nil installs the built-in set.
	Tools []Tool
	// Dynamic supplies workspace-scoped tools such as the MCP client's. Nil
	// advertises only the static set.
	Dynamic DynamicTools
	// Attachments stores media a tool produces. Nil makes media reads fail
	// closed.
	Attachments AttachmentStore
	// SearchBinDir is the bundled search directory the daemon verified. Empty
	// means no bundled ripgrep is available.
	SearchBinDir string
	// ShellPath overrides shell discovery.
	ShellPath string
	// ShellDefaultTimeoutMs overrides the shell default timeout (<=0 uses default).
	ShellDefaultTimeoutMs int64
	// ShellMaxTimeoutMs overrides the shell maximum timeout (<=0 uses default).
	ShellMaxTimeoutMs int64
	// ToolOutputMaxLines overrides the inline output line cap (<=0 uses default).
	ToolOutputMaxLines int64
	// ToolOutputMaxBytes overrides the inline output byte cap (<=0 uses default).
	ToolOutputMaxBytes int64
	// EditPrefixStrip enables auto-stripping read line-number prefixes from
	// oldString as a fallback matcher (nil defaults to enabled).
	EditPrefixStrip *bool
	// EditLineTrimmed enables the unique-only line-trimmed fallback matcher
	// for non-replaceAll edits (default false).
	EditLineTrimmed bool
	// Jobs starts background shell runs. Nil makes a background call fail.
	Jobs JobStarter
	// Questions asks the user and blocks. Nil makes a question call fail
	// closed.
	Questions QuestionAsker
	// Todos owns the session todo list. Nil makes a todo call fail closed.
	Todos TodoStore
	// Automations is the scheduled-task service the Cron tools call. Nil makes
	// those tools fail closed.
	Automations AutomationService
	// Hooks receives tool execute hooks and shell create hooks. Nil runs no
	// hooks.
	Hooks *hook.Registry
	// PathLocks optionally shares an existing PathLocks set (e.g. with a
	// policy-restricted background tool runtime). Nil creates a fresh set.
	PathLocks *PathLocks
}

// Runtime executes tool calls.
type Runtime struct {
	// builtins are the static tools keyed by name.
	builtins map[string]Tool
	// definitions is the sorted advertised set.
	definitions     []provider.ToolDefinition
	dynamic         DynamicTools
	gate            Authorizer
	log             *slog.Logger
	locks           *PathLocks
	attachments     AttachmentStore
	searchBin       string
	shellPath       string
	shellDefMs      int64
	shellMaxMs      int64
	outMaxLines     int64
	outMaxBytes     int64
	editPrefixStrip *bool
	editLineTrimmed bool
	jobs            JobStarter
	questions       QuestionAsker
	todos           TodoStore
	automations     AutomationService
	hooks           *hook.Registry
}

// NewRuntime returns a runtime with the configured tools.
func NewRuntime(opts Options) *Runtime {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Tools == nil {
		opts.Tools = Builtins()
	}
	locks := opts.PathLocks
	if locks == nil {
		locks = NewPathLocks()
	}
	runtime := &Runtime{
		builtins:        make(map[string]Tool, len(opts.Tools)),
		gate:            opts.Gate,
		log:             opts.Logger,
		locks:           locks,
		attachments:     opts.Attachments,
		searchBin:       opts.SearchBinDir,
		shellPath:       opts.ShellPath,
		shellDefMs:      opts.ShellDefaultTimeoutMs,
		shellMaxMs:      opts.ShellMaxTimeoutMs,
		outMaxLines:     opts.ToolOutputMaxLines,
		outMaxBytes:     opts.ToolOutputMaxBytes,
		editPrefixStrip: opts.EditPrefixStrip,
		editLineTrimmed: opts.EditLineTrimmed,
		jobs:            opts.Jobs,
		questions:       opts.Questions,
		todos:           opts.Todos,
		automations:     opts.Automations,
		hooks:           opts.Hooks,
		dynamic:         opts.Dynamic,
	}
	for _, tool := range opts.Tools {
		runtime.builtins[tool.Name()] = tool
	}
	runtime.definitions = definitionsOf(runtime.builtins)
	return runtime
}

// definitionsOf renders a tool map as the sorted advertised set.
func definitionsOf(tools map[string]Tool) []provider.ToolDefinition {
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	sort.Strings(names)
	definitions := make([]provider.ToolDefinition, 0, len(names))
	for _, name := range names {
		tool := tools[name]
		definitions = append(definitions, provider.ToolDefinition{
			Name:         name,
			Description:  tool.Description(),
			InputSchema:  tool.InputSchema(),
			OutputSchema: outputSchemaOf(tool),
		})
	}
	return definitions
}

// Builtins returns the built-in tool set.
func Builtins() []Tool {
	return []Tool{
		&Read{}, &Write{}, &Edit{}, &Glob{}, &Grep{}, &Patch{}, &Shell{}, &Question{}, &Todo{}, &Subagent{}, &Skill{},
		&CronCreate{}, &CronUpdate{}, &CronList{}, &CronDelete{}, &CronPauseSelf{},
	}
}

// WithGate returns a shallow runtime view that executes the same built-in
// tools and PathLocks with a different permission gate. Dynamic (MCP) tools
// and execute hooks are disabled on the view so policy-restricted callers
// cannot have inputs rewritten or reach MCP tools through it.
func (r *Runtime) WithGate(gate Authorizer) *Runtime {
	cp := *r
	cp.gate = gate
	cp.dynamic = nil
	cp.hooks = nil
	return &cp
}

// Definitions returns the advertised static tool definitions, sorted by name.
func (r *Runtime) Definitions() []provider.ToolDefinition {
	return append([]provider.ToolDefinition(nil), r.definitions...)
}

// DefinitionsFor returns the advertised tools of one workspace: the static set
// plus whatever dynamic tools the provider supplies. It is what a turn's
// provider request carries, so a tool of a failed server is never advertised.
func (r *Runtime) DefinitionsFor(workspaceID string) []provider.ToolDefinition {
	static := r.Definitions()
	if r.dynamic == nil {
		return static
	}
	extra := r.dynamic.Tools(workspaceID)
	if len(extra) == 0 {
		return static
	}
	byName := make(map[string]Tool, len(static)+len(extra))
	for _, name := range sortedNames(static) {
		if tool, ok := r.builtins[name]; ok {
			byName[name] = tool
		}
	}
	for _, tool := range extra {
		if tool == nil || tool.Name() == "" {
			continue
		}
		// A static tool always wins a name conflict: an MCP server cannot
		// shadow read, shell, or another built-in.
		if _, exists := byName[tool.Name()]; exists {
			continue
		}
		byName[tool.Name()] = tool
	}
	return definitionsOf(byName)
}

// sortedNames returns the definition names in order.
func sortedNames(definitions []provider.ToolDefinition) []string {
	names := make([]string, len(definitions))
	for i, definition := range definitions {
		names[i] = definition.Name
	}
	return names
}

// resolve returns the tool for one call: a static tool first, then the
// workspace's dynamic set.
func (r *Runtime) resolve(workspaceID, name string) Tool {
	if tool, ok := r.builtins[name]; ok {
		return tool
	}
	if r.dynamic == nil {
		return nil
	}
	for _, tool := range r.dynamic.Tools(workspaceID) {
		if tool != nil && tool.Name() == name {
			return tool
		}
	}
	return nil
}

// Execute runs one call: validate, authorize, then perform the side effect.
// A nil failure means the call succeeded. A bare user permission reject or
// bare question dismissal returns a Failure with Failure.Control wrapping
// ErrControlInterrupt (and durable failure type "aborted"). Execute never
// panics on bad model input.
func (r *Runtime) Execute(ctx context.Context, env *Env, call Call) (*Result, *Failure) {
	// Fill defaults on a copy: a caller may share one Env across concurrent
	// calls.
	filled := *env
	if filled.Locks == nil {
		filled.Locks = r.locks
	}
	if filled.Attachments == nil {
		filled.Attachments = r.attachments
	}
	if filled.SearchBinDir == "" {
		filled.SearchBinDir = r.searchBin
	}
	if filled.ShellPath == "" {
		filled.ShellPath = r.shellPath
	}
	if filled.ShellDefaultTimeoutMs <= 0 {
		filled.ShellDefaultTimeoutMs = r.shellDefMs
	}
	if filled.ShellMaxTimeoutMs <= 0 {
		filled.ShellMaxTimeoutMs = r.shellMaxMs
	}
	if filled.ToolOutputMaxLines <= 0 {
		filled.ToolOutputMaxLines = r.outMaxLines
	}
	if filled.ToolOutputMaxBytes <= 0 {
		filled.ToolOutputMaxBytes = r.outMaxBytes
	}
	if filled.EditPrefixStrip == nil {
		filled.EditPrefixStrip = r.editPrefixStrip
	}
	if !filled.EditLineTrimmed {
		filled.EditLineTrimmed = r.editLineTrimmed
	}
	if len(filled.MemoryRoots) > 0 {
		filled.MemoryRoots = memory.CanonicalRoots(filled.MemoryRoots)
	}
	if filled.Jobs == nil {
		filled.Jobs = r.jobs
	}
	if filled.Questions == nil {
		filled.Questions = r.questions
	}
	if filled.Todos == nil {
		filled.Todos = r.todos
	}
	if filled.Automations == nil {
		filled.Automations = r.automations
	}
	if filled.Hooks == nil {
		filled.Hooks = r.hooks
	}
	env = &filled
	callID := call.ID
	// The call ID is tool-visible so a produced attachment can name its
	// owner. It is copied, never mutated on a shared Env.
	withCall := *env
	withCall.CallID = call.ID
	env = &withCall
	progressGate := newProgressGate(ctx, env.Progress, env.CallID, call.Name, env.MessageID)
	env.Progress = progressGate.report
	defer progressGate.finish()

	// Decode twice so an in-place mutation of event.Input (a map or slice
	// edited by the hook) is distinguishable from the model's original input.
	originalInput := decodeHookValue(call.Input)
	inputValue := decodeHookValue(call.Input)
	if env.Hooks != nil && env.Hooks.Has(hook.DomainTool, hook.HookExecuteBefore, "") {
		event := &hook.ToolExecuteBefore{
			Tool:      call.Name,
			SessionID: env.SessionID,
			Agent:     hookAgentID(env.AgentID),
			MessageID: env.MessageID,
			ID:        callID,
			Input:     inputValue,
		}
		if err := env.Hooks.TriggerToolExecuteBefore(event); err != nil {
			return nil, failureFromHookError(err)
		}
		if event.Tool != call.Name {
			call.Name = event.Tool
		}
		if !reflect.DeepEqual(originalInput, event.Input) {
			raw, marshalErr := json.Marshal(event.Input)
			if marshalErr != nil {
				return nil, newFailure("tool_error", "The tool input hook produced input that is not valid JSON.")
			}
			call.Input = raw
		}
		inputValue = event.Input
	}
	afterFailure := func(failure *Failure) (*Result, *Failure) {
		return applyToolExecuteAfter(env, call.Name, callID, inputValue, nil, failure)
	}

	// Tool resolution follows execute.before, as in OpenCode, so a hook may
	// repair a renamed or unknown tool before the call is resolved.
	progressGate.setTool(call.Name)
	tool := r.resolve(env.WorkspaceID, call.Name)
	if tool == nil {
		return afterFailure(newFailure("unknown_tool", fmt.Sprintf("Unknown tool: %s", call.Name)))
	}
	obs := stageObserverFromContext(ctx)
	var (
		plan      *Plan
		err       error
		stageTime time.Time
	)
	if obs != nil {
		stageTime = time.Now()
	}
	if contextual, ok := tool.(ContextPreparer); ok {
		plan, err = contextual.PrepareContext(ctx, call.Input, env)
	} else {
		plan, err = tool.Prepare(call.Input, env)
	}
	if obs != nil {
		callStageObserver(obs, StagePrepare, time.Since(stageTime))
	}
	if err != nil {
		return afterFailure(failureOf(err, r.log))
	}

	if r.gate == nil {
		return nil, newFailure("internal_error", "The tool runtime has no permission gate.")
	}
	stages := plan.Stages
	if len(stages) == 0 {
		stages = []Stage{{Checks: plan.Checks, Required: plan.Required, Metadata: plan.Metadata}}
	}
	if obs != nil {
		stageTime = time.Now()
	}
	var authorizeErr error
	for _, stage := range stages {
		if len(stage.Checks) == 0 {
			continue
		}
		if authorizeErr = r.gate.Authorize(ctx, permission.Request{
			SessionID:   env.SessionID,
			WorkspaceID: env.WorkspaceID,
			ToolCallID:  call.ID,
			Tool:        call.Name,
			Checks:      stage.Checks,
			Required:    stage.Required,
			Message:     plan.Message,
			Metadata:    stage.Metadata,
			IncludeAll:  stage.IncludeAll,
			AgentRules:  env.AgentRules,
			AgentID:     env.AgentID,
			MessageID:   env.MessageID,
		}); authorizeErr != nil {
			break
		}
	}
	if obs != nil {
		callStageObserver(obs, StagePermission, time.Since(stageTime))
	}
	if authorizeErr != nil {
		return afterFailure(authorizationFailure(authorizeErr))
	}

	if obs != nil {
		stageTime = time.Now()
	}
	result, err := plan.Run(ctx)
	if obs != nil {
		callStageObserver(obs, StageRun, time.Since(stageTime))
	}
	if err != nil {
		return afterFailure(failureOf(err, r.log))
	}
	if result == nil {
		result = &Result{}
	}
	if failure := validateResultOutput(tool, result.Output); failure != nil {
		return afterFailure(failure)
	}
	result, failure := applyToolExecuteAfter(env, call.Name, callID, inputValue, result, nil)
	if failure != nil {
		return nil, failure
	}
	if failure := validateResultOutput(tool, result.Output); failure != nil {
		return nil, failure
	}
	result.Content = normalizeToolContent(result.Content, result.Output)
	return result, nil
}

// failureOf converts a tool error into the model-facing failure. A control
// decline stays typed on Failure.Control so the agent can interrupt the step
// even though the call also records an aborted terminal fact.
func failureOf(err error, logger *slog.Logger) *Failure {
	var control *controlInterruptError
	if errors.As(err, &control) {
		return controlFailure(control.message)
	}
	var toolErr *Error
	if errors.As(err, &toolErr) {
		failure := newFailure(toolErr.Type, toolErr.Message)
		failure.Metadata = toolErr.Metadata
		return failure
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return newFailure("aborted", "The tool call was cancelled.")
	}
	logger.Error("tool: internal failure", "error", err)
	return newFailure("internal_error", "The tool call failed because of an internal error.")
}

// authorizationFailure converts a gate outcome into a tool failure. Matching
// OpenCode V2, a bare user reject (Permission.DeclinedError) interrupts the
// step, while a reject with feedback (Permission.CorrectedError) and rule or
// policy blocks (Permission.BlockedError) remain model-facing failures.
// RuleBlockedMessage is the model-facing text for a permission rule block
// (Permission.BlockedError counterpart), distinct from hook or policy blocks.
const RuleBlockedMessage = "Blocked by a permission rule"

func authorizationFailure(err error) *Failure {
	switch {
	case errors.Is(err, permission.ErrPolicyDenied):
		return newFailure("policy_denied", "Blocked by configuration policy")
	case errors.Is(err, permission.ErrDeniedByRule):
		return newFailure("permission_denied", RuleBlockedMessage)
	case errors.Is(err, permission.ErrCancelled):
		return newFailure("aborted", "The tool call was cancelled.")
	}
	var hookDenied *permission.HookDeniedError
	if errors.As(err, &hookDenied) {
		if hookDenied.Message != "" {
			return newFailure("permission_denied", hookDenied.Message)
		}
		return newFailure("permission_denied", "Blocked by a permission hook.")
	}
	var rejected *permission.RejectedError
	if errors.As(err, &rejected) {
		if rejected.Message == "" {
			return controlFailure("The user rejected this tool call.")
		}
		return newFailure("permission_rejected", rejected.Message)
	}
	return newFailure("internal_error", "The tool call failed because of an internal error.")
}

func controlFailure(message string) *Failure {
	failure := newFailure("aborted", message)
	failure.Control = ErrControlInterrupt
	return failure
}

// newFailure builds the standard failure shape: the model reads Message as a
// text part.
func newFailure(failureType, message string) *Failure {
	return &Failure{
		Type:    failureType,
		Message: message,
		Content: []protocol.ToolContentPart{{Type: "text", Text: message}},
	}
}

// invalidInput builds the standard invalid_tool_input failure.
func invalidInput(tool string, format string, args ...any) *Error {
	return &Error{
		Type:    "invalid_tool_input",
		Message: fmt.Sprintf("Invalid input for tool "+tool+": "+format, args...),
	}
}
