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
	"sort"

	"github.com/ijkzen/artemis/internal/jobs"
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
	// Run performs the side effect. It runs only after every check allows.
	Run func(ctx context.Context) (*Result, error)
}

// Result is one successful tool result.
type Result struct {
	Content  []protocol.ToolContentPart
	Metadata json.RawMessage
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

// Failure is the terminal outcome of a failed call.
type Failure struct {
	Type     string
	Message  string
	Content  []protocol.ToolContentPart
	Metadata json.RawMessage
}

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

// DefaultAgentID is the built-in agent profile exported as ARTEMIS_AGENT
// until agent selection lands. It is the protocol's default so a child session
// and its parent agree on the profile.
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
	Tracker   *Tracker
	// Locks serializes write and edit per canonical path.
	Locks *PathLocks
	// Attachments stores media a tool produces, such as an image or PDF read.
	Attachments AttachmentStore
	// ToolOutputDir is the state directory's tool-output root. A result that
	// exceeds the inline cap is spilled here; empty disables spilling.
	ToolOutputDir string
	// SearchBinDir is prepended to the shell PATH. It holds the pinned
	// ripgrep; empty means this build has no bundled search binary.
	SearchBinDir string
	// ShellPath overrides shell discovery. Empty discovers bash then sh.
	ShellPath string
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
	// AgentID is the running agent profile, exported as ARTEMIS_AGENT. Empty
	// means the built-in build profile until profiles land.
	AgentID string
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

// Options configures a runtime.
type Options struct {
	// Gate decides every call. A nil gate fails every call closed; there is
	// no auto-approve path.
	Gate Authorizer
	// Logger receives internal failures. Nil means slog.Default.
	Logger *slog.Logger
	// Tools are the available tools. Nil installs the built-in set.
	Tools []Tool
	// Attachments stores media a tool produces. Nil makes media reads fail
	// closed.
	Attachments AttachmentStore
	// SearchBinDir is the bundled search directory the daemon verified. Empty
	// means no bundled ripgrep is available.
	SearchBinDir string
	// ShellPath overrides shell discovery.
	ShellPath string
	// Jobs starts background shell runs. Nil makes a background call fail.
	Jobs JobStarter
	// Questions asks the user and blocks. Nil makes a question call fail
	// closed.
	Questions QuestionAsker
	// Todos owns the session todo list. Nil makes a todo call fail closed.
	Todos TodoStore
}

// Runtime executes tool calls.
type Runtime struct {
	tools map[string]Tool
	// definitions is the sorted advertised set.
	definitions []provider.ToolDefinition
	gate        Authorizer
	log         *slog.Logger
	tracker     *Tracker
	locks       *PathLocks
	attachments AttachmentStore
	searchBin   string
	shellPath   string
	jobs        JobStarter
	questions   QuestionAsker
	todos       TodoStore
}

// NewRuntime returns a runtime with the configured tools.
func NewRuntime(opts Options) *Runtime {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Tools == nil {
		opts.Tools = Builtins()
	}
	runtime := &Runtime{
		tools:       make(map[string]Tool, len(opts.Tools)),
		gate:        opts.Gate,
		log:         opts.Logger,
		tracker:     NewTracker(),
		locks:       NewPathLocks(),
		attachments: opts.Attachments,
		searchBin:   opts.SearchBinDir,
		shellPath:   opts.ShellPath,
		jobs:        opts.Jobs,
		questions:   opts.Questions,
		todos:       opts.Todos,
	}
	for _, tool := range opts.Tools {
		runtime.tools[tool.Name()] = tool
	}
	names := make([]string, 0, len(runtime.tools))
	for name := range runtime.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	runtime.definitions = make([]provider.ToolDefinition, 0, len(names))
	for _, name := range names {
		tool := runtime.tools[name]
		runtime.definitions = append(runtime.definitions, provider.ToolDefinition{
			Name:        name,
			Description: tool.Description(),
			InputSchema: tool.InputSchema(),
		})
	}
	return runtime
}

// Builtins returns the built-in tool set.
func Builtins() []Tool {
	return []Tool{&Read{}, &Write{}, &Edit{}, &Shell{}, &Question{}, &Todo{}, &Subagent{}, &Skill{}}
}

// Definitions returns the advertised tool definitions, sorted by name.
func (r *Runtime) Definitions() []provider.ToolDefinition {
	return append([]provider.ToolDefinition(nil), r.definitions...)
}

// Tracker returns the runtime's read tracker.
func (r *Runtime) Tracker() *Tracker {
	return r.tracker
}

// Execute runs one call: validate, authorize, then perform the side effect.
// A nil failure means the call succeeded. Execute never panics on bad model
// input.
func (r *Runtime) Execute(ctx context.Context, env *Env, call Call) (*Result, *Failure) {
	tool := r.tools[call.Name]
	if tool == nil {
		return nil, newFailure("unknown_tool", fmt.Sprintf("Unknown tool: %s", call.Name))
	}
	// Fill defaults on a copy: a caller may share one Env across concurrent
	// calls.
	filled := *env
	if filled.Tracker == nil {
		filled.Tracker = r.tracker
	}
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
	if filled.Jobs == nil {
		filled.Jobs = r.jobs
	}
	if filled.Questions == nil {
		filled.Questions = r.questions
	}
	if filled.Todos == nil {
		filled.Todos = r.todos
	}
	env = &filled
	// The call ID is tool-visible so a produced attachment can name its
	// owner. It is copied, never mutated on a shared Env.
	withCall := *env
	withCall.CallID = call.ID
	env = &withCall

	plan, err := tool.Prepare(call.Input, env)
	if err != nil {
		return nil, failureOf(err, r.log)
	}

	if r.gate == nil {
		return nil, newFailure("internal_error", "The tool runtime has no permission gate.")
	}
	if err := r.gate.Authorize(ctx, permission.Request{
		SessionID:   env.SessionID,
		WorkspaceID: env.WorkspaceID,
		ToolCallID:  call.ID,
		Tool:        call.Name,
		Checks:      plan.Checks,
		Required:    plan.Required,
		Message:     plan.Message,
		Metadata:    plan.Metadata,
	}); err != nil {
		return nil, authorizationFailure(err)
	}

	result, err := plan.Run(ctx)
	if err != nil {
		return nil, failureOf(err, r.log)
	}
	if result == nil {
		result = &Result{}
	}
	return result, nil
}

// failureOf converts a tool error into the model-facing failure.
func failureOf(err error, logger *slog.Logger) *Failure {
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

// authorizationFailure converts a gate outcome into a tool failure.
func authorizationFailure(err error) *Failure {
	message := ""
	failureType := ""
	switch {
	case errors.Is(err, permission.ErrPolicyDenied):
		failureType, message = "policy_denied", "Blocked by configuration policy"
	case errors.Is(err, permission.ErrDeniedByRule):
		failureType, message = "permission_denied", "Blocked by a permission rule"
	case errors.Is(err, permission.ErrCancelled):
		failureType, message = "aborted", "The tool call was cancelled."
	default:
		var rejected *permission.RejectedError
		if errors.As(err, &rejected) {
			failureType, message = "permission_rejected", rejected.Message
			if message == "" {
				message = "The user rejected this tool call."
			}
			break
		}
		failureType, message = "internal_error", "The tool call failed because of an internal error."
	}
	return newFailure(failureType, message)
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
