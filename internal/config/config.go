package config

import (
	"time"

	"github.com/ijkzen/artemis/internal/secret"
)

// Severity is a diagnostic's importance. An error drops the affected document
// or leaf; it never prevents startup.
type Severity string

// Diagnostic severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Diagnostic codes. They are stable strings a client may branch on.
const (
	// CodeParse reports a document that could not be decoded as JSONC.
	CodeParse = "config_parse_error"
	// CodeInvalidType reports a leaf whose JSON type does not match its key.
	CodeInvalidType = "config_invalid_type"
	// CodeUnknownKey reports a key outside the supported schema. The key is
	// dropped.
	CodeUnknownKey = "config_unknown_key"
	// CodeScopeViolation reports a project key that would widen authority.
	// The key is dropped.
	CodeScopeViolation = "config_project_scope_violation"
	// CodeSubstitution reports a substitution in project config, which is
	// literal-only. The value is dropped.
	CodeSubstitution = "config_project_substitution"
	// CodeSensitivePath reports a project instruction or skill path that
	// resolves to a sensitive file. The path is dropped.
	CodeSensitivePath = "config_project_sensitive_path"
	// CodeRemoteProvider reports a project provider or model that is remote or
	// credentialed. It is dropped.
	CodeRemoteProvider = "config_project_remote_provider"
	// CodeEnvUnset reports an environment reference that did not resolve. The
	// leaf is dropped.
	CodeEnvUnset = "config_env_unset"
	// CodeFileUnreadable reports a {file:} reference that could not be read.
	// The leaf is dropped.
	CodeFileUnreadable = "config_file_unreadable"
	// CodeDisabled reports a definition removed by disabled.
	CodeDisabled = "config_disabled"
	// CodeAlias reports an OpenCode V1 alias normalized at load.
	CodeAlias = "config_alias"
	// CodeDegraded reports a workspace whose project config could not load in
	// full. It is an error diagnostic; startup continues.
	CodeDegraded = "config_degraded"
	// CodeUnsupportedMCP reports an MCP transport or feature outside v1. The
	// server entry is dropped.
	CodeUnsupportedMCP = "config_unsupported_mcp"
	// CodeImportRejected reports a source entry the one-way OpenCode import
	// refuses: an escaping or oversized definition file, an unsupported file
	// type, or a credential that is not an API key. The entry is not copied.
	CodeImportRejected = "config_import_rejected"
)

// Diagnostic is one structured validation finding. Message never contains a
// substituted secret value.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	// Path is the JSON path inside the document, for example
	// "permissions.rules[2].effect".
	Path string `json:"path,omitempty"`
	// Source is the document or directory the finding came from.
	Source  string `json:"source,omitempty"`
	Message string `json:"message"`
}

// Scope names the authority a source or resolution carries.
type Scope string

// Scopes, low to high.
const (
	// ScopeGlobal is the user-wide configuration. Only global and explicit
	// scopes may carry credentials and remote provider endpoints.
	ScopeGlobal Scope = "global"
	// ScopeProject is a workspace's repository-controlled configuration.
	ScopeProject Scope = "project"
	// ScopeExplicit is a file or in-memory override supplied by the user.
	ScopeExplicit Scope = "explicit"
)

// SourceKind names what a source contributes.
type SourceKind string

// Source kinds.
const (
	SourceConfig      SourceKind = "config"
	SourceCompat      SourceKind = "compatibility"
	SourceDefinitions SourceKind = "definitions"
	SourceExplicit    SourceKind = "explicit"
)

// Source is one resolved input in precedence order.
type Source struct {
	Path  string     `json:"path"`
	Scope Scope      `json:"scope"`
	Kind  SourceKind `json:"kind"`
	Hash  string     `json:"hash,omitempty"`
}

// DefinitionKind names a resolved agent or command definition file.
type DefinitionKind string

// Definition kinds discovered from the definition directories.
const (
	DefinitionSkill   DefinitionKind = "skill"
	DefinitionAgent   DefinitionKind = "agent"
	DefinitionCommand DefinitionKind = "command"
)

// Definition is one agent, command, or skill discovered from a compatibility
// or definition directory, in precedence order.
type Definition struct {
	ID     string         `json:"id"`
	Kind   DefinitionKind `json:"kind"`
	Path   string         `json:"path"`
	Source SourceKind     `json:"source"`
	Scope  Scope          `json:"scope"`
}

// Rule is one ordered permission statement contributed by configuration. The
// built-in base rules live in the permission package; these layer over them.
type Rule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// Policy is one ordered hard-deny statement. A project policy may only ask or
// deny; an allow is dropped with a diagnostic.
type Policy struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// ShellSettings is the configured shell. Path is global-only.
type ShellSettings struct {
	Path             string `json:"path,omitempty"`
	DefaultTimeoutMs int64  `json:"defaultTimeoutMs,omitempty"`
	MaxTimeoutMs     int64  `json:"maxTimeoutMs,omitempty"`
}

// Limits are the resource bounds configuration may lower. A project value may
// never raise a global value.
type Limits struct {
	ExecutionsProvider int   `json:"executionsProvider,omitempty"`
	JobsSession        int   `json:"jobsSession,omitempty"`
	JobsGlobal         int   `json:"jobsGlobal,omitempty"`
	PTYsWorkspace      int   `json:"ptysWorkspace,omitempty"`
	PTYsGlobal         int   `json:"ptysGlobal,omitempty"`
	Inbox              int   `json:"inbox,omitempty"`
	SubagentDepth      int64 `json:"subagentDepth,omitempty"`
	SubagentFanOut     int   `json:"subagentFanOut,omitempty"`
}

// SnapshotSettings controls step snapshots. A project may not disable them.
// Snapshot retention has no step or age bounds: snapshots follow OpenCode V2
// and are never pruned by retention (ADR-0021).
type SnapshotSettings struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// RetentionSettings bounds how long Artemis keeps generated data.
type RetentionSettings struct {
	ToolOutputHours int64 `json:"toolOutputHours,omitempty"`
}

// ToolOutputSettings bounds tool output. A project may only lower the values.
type ToolOutputSettings struct {
	MaxLines       int64 `json:"maxLines,omitempty"`
	MaxBytes       int64 `json:"maxBytes,omitempty"`
	RetentionHours int64 `json:"retentionHours,omitempty"`
}

// StopHookSetting is one deterministic external command run before a turn
// finishes. Configured from global settings only (ADR-0002).
type StopHookSetting struct {
	Command   []string `json:"command,omitempty"`
	TimeoutMs int64    `json:"timeoutMs,omitempty"`
}

// HarnessSettings configures the P1 agent-loop guardrails and edit matching
// policies. Nil boolean pointers keep their documented runtime defaults
// (repeatGuard/noActionGuard/verifyEditGuard/editPrefixStrip default true;
// streamLoopGuard/editLineTrimmed default false). Global-only section.
type HarnessSettings struct {
	RepeatGuard              *bool             `json:"repeatGuard,omitempty"`
	NoActionGuard            *bool             `json:"noActionGuard,omitempty"`
	AnomalyWarningBudget     int               `json:"anomalyWarningBudget,omitempty"`
	StreamLoopGuard          *bool             `json:"streamLoopGuard,omitempty"`
	MaxSteps                 int               `json:"maxSteps,omitempty"`
	VerifyEditGuard          *bool             `json:"verifyEditGuard,omitempty"`
	MaxVerifyNudges          int               `json:"maxVerifyNudges,omitempty"`
	MaxStopHookContinuations int               `json:"maxStopHookContinuations,omitempty"`
	StopHooks                []StopHookSetting `json:"stopHooks,omitempty"`
	EditPrefixStrip          *bool             `json:"editPrefixStrip,omitempty"`
	EditLineTrimmed          *bool             `json:"editLineTrimmed,omitempty"`
	MaxRetries               *int              `json:"maxRetries,omitempty"`
}

// PairLink values select the typed server link a pairing offers. `auto`
// (the default) pairs over the relay when the stanza is complete and direct
// otherwise; `relay` requires it; `direct` opts out and pairs over the
// server's own endpoint even with a relay configured.
const (
	PairLinkAuto   = "auto"
	PairLinkRelay  = "relay"
	PairLinkDirect = "direct"
)

// RelaySettings is the server's one relay stanza: the relay URL, the relay ID
// the server registers with, the relay token it authenticates with, the
// display name it carries, and the pairing-link selection. The whole section
// is global-only, and the token is a credential the config API redacts.
type RelaySettings struct {
	URL     string `json:"url,omitempty"`
	RelayID string `json:"relayId,omitempty"`
	Token   string `json:"token,omitempty"`
	Name    string `json:"name,omitempty"`
	// PairLink is auto, relay, or direct. Zero means auto.
	PairLink string `json:"pairLink,omitempty"`
	// PairLinkSet reports that the document named pair_link explicitly.
	PairLinkSet bool `json:"-"`
}

// AuthType names how a provider authenticates.
type AuthType string

// Provider auth types.
const (
	AuthNone  AuthType = "none"
	AuthValue AuthType = "value"
	AuthEnv   AuthType = "env"
	AuthStore AuthType = "store"
)

// Auth is a provider's credential source. Value redacts itself everywhere and
// is never returned by the config API.
type Auth struct {
	Type  AuthType      `json:"type,omitempty"`
	Value secret.Secret `json:"value,omitempty"`
	Env   []string      `json:"env,omitempty"`
}

// Provider is one configured model provider. Project config may define only a
// credential-free loopback provider.
type Provider struct {
	ID   string `json:"-"`
	Name string `json:"name,omitempty"`
	// Protocol is the HTTP wire protocol: openai-chat, openai-responses, or
	// anthropic-messages (plus their config aliases). No provider WebSocket
	// protocol exists (user decision, V2 alignment #22).
	Protocol string            `json:"protocol,omitempty"`
	BaseURL  string            `json:"baseURL,omitempty"`
	Auth     Auth              `json:"auth,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	// Body is the provider request overlay merged into every HTTP inference
	// request body; it never selects WebSocket, native compaction (V2 alignment
	// #20), or provider-hosted tools (V2 alignment #22).
	Body  map[string]any `json:"body,omitempty"`
	TLS   map[string]any `json:"tls,omitempty"`
	Proxy string         `json:"proxy,omitempty"`
	// Models holds raw per-model overlays under providers.<id>.models.
	// Provider and model compaction settings are not typed fields here: a
	// provider compaction declaration never routes to a native /compact call.
	Models map[string]any `json:"models,omitempty"`
	// ReasoningField sets the JSON field used to replay prior assistant
	// reasoning in openai-chat requests (e.g. "reasoning_content"). nil uses
	// the default: "reasoning_content" on compatible endpoints and "" (no
	// replay) on official OpenAI / Azure OpenAI. An explicit "" disables replay.
	ReasoningField *string `json:"reasoningField,omitempty"`
	// Project marks a provider contributed by project config. Such a provider
	// may not consume global credentials, including catalog env names and the
	// credential store; it must declare auth type none to be available.
	Project bool `json:"-"`
	// Disabled removes the provider from resolution.
	Disabled bool `json:"disabled,omitempty"`
}

// Agent is one agent profile definition from config.
type Agent struct {
	ID           string `json:"-"`
	Model        string `json:"model,omitempty"`
	ThoughtLevel string `json:"thoughtLevel,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	Description  string `json:"description,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
}

// Command is one command definition from config.
type Command struct {
	ID          string `json:"-"`
	Model       string `json:"model,omitempty"`
	Description string `json:"description,omitempty"`
	Template    string `json:"template,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// MCPServer is one MCP server declaration. Both global and project servers
// default to enabled; an explicit `enabled: false` or `disabled: true` switches
// one off.
type MCPServer struct {
	ID      string   `json:"-"`
	Type    string   `json:"type,omitempty"`
	Command []string `json:"command,omitempty"`
	URL     string   `json:"url,omitempty"`
	// Cwd is the stdio working directory. Empty uses the workspace root. A
	// project-declared server may not set it.
	Cwd string `json:"cwd,omitempty"`
	// Headers are the static Streamable HTTP headers. Global-only.
	Headers map[string]string `json:"headers,omitempty"`
	// Env is merged into the sanitized stdio child environment. Global-only.
	Env map[string]string `json:"env,omitempty"`
	// Credential names a credential-store object under mcp/<server> shaped
	// {"headers": {...}, "environment": {...}}; its values merge under the
	// explicit ones. Global-only.
	Credential string `json:"credential,omitempty"`
	TimeoutMs  int64  `json:"timeoutMs,omitempty"`
	// ProtocolVersion is the MCP protocol revision the client offers: empty
	// negotiates the newest era the server accepts, "legacy" speaks the
	// pre-v2 era, "2026-07-28" pins that revision.
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	// Isolation shares one stdio process across the workspace's sessions when
	// "workspace"; empty keeps one per session.
	Isolation string `json:"isolation,omitempty"`
	// Enabled is the declaration's switch. A server of either source connects
	// unless the document explicitly switches it off; EnabledSet
	// distinguishes an explicit false from an absent key.
	Enabled bool `json:"enabled,omitempty"`
	// EnabledSet reports that the declaration explicitly switched the server
	// on or off (`enabled` or `disabled`).
	EnabledSet bool `json:"-"`
	// Project marks a server contributed by project config. It auto-connects
	// by default like a global server and is still subject to the MCP
	// permission gate on every tool call.
	Project bool `json:"-"`
}

// CompactionKeepSettings bounds the verbatim recent text kept beside a summary.
type CompactionKeepSettings struct {
	Tokens *int64 `json:"tokens,omitempty"`
}

// CompactionSettings controls text-summary compaction. Buffer keeps that many
// tokens free below the model's context window; nil uses the upstream default.
type CompactionSettings struct {
	Auto   *bool                  `json:"auto,omitempty"`
	Buffer *int64                 `json:"buffer,omitempty"`
	Keep   CompactionKeepSettings `json:"keep,omitempty"`
}

// Settings is the merged, typed configuration.
type Settings struct {
	Model         string                   `json:"model,omitempty"`
	Compaction    CompactionSettings       `json:"compaction,omitempty"`
	DefaultAgent  string                   `json:"defaultAgent,omitempty"`
	UpdateChannel string                   `json:"updateChannel,omitempty"`
	Shell         ShellSettings            `json:"shell,omitempty"`
	Permissions   []Rule                   `json:"permissions,omitempty"`
	Policies      []Policy                 `json:"policies,omitempty"`
	Providers     map[string]Provider      `json:"providers,omitempty"`
	Agents        map[string]Agent         `json:"agents,omitempty"`
	Commands      map[string]Command       `json:"commands,omitempty"`
	Instructions  []string                 `json:"instructions,omitempty"`
	Skills        []string                 `json:"skills,omitempty"`
	Limits        Limits                   `json:"limits,omitempty"`
	Snapshot      SnapshotSettings         `json:"snapshot,omitempty"`
	Retention     RetentionSettings        `json:"retention,omitempty"`
	ToolOutput    ToolOutputSettings       `json:"toolOutput,omitempty"`
	Harness       HarnessSettings          `json:"harness,omitempty"`
	Server        map[string]any           `json:"server,omitempty"`
	Relay         RelaySettings            `json:"relay,omitempty"`
	Catalog       map[string]any           `json:"catalog,omitempty"`
	Secrets       map[string]any           `json:"secrets,omitempty"`
	Credentials   map[string]secret.Secret `json:"credentials,omitempty"`
	MCP           map[string]MCPServer     `json:"mcp,omitempty"`
	Worktree      map[string]any           `json:"worktree,omitempty"`
	Disabled      []string                 `json:"disabled,omitempty"`
	Definitions   []Definition             `json:"definitions,omitempty"`
}

// DefaultSettings returns the built-in layer. Every later layer overwrites or
// tightens these values.
func DefaultSettings() Settings {
	enabled := true
	compactionAuto := true
	compactionKeep := int64(15_000)
	return Settings{
		DefaultAgent:  "build",
		UpdateChannel: "stable",
		Compaction: CompactionSettings{
			Auto: &compactionAuto,
			Keep: CompactionKeepSettings{Tokens: &compactionKeep},
		},
		Shell: ShellSettings{
			DefaultTimeoutMs: 120_000,
			MaxTimeoutMs:     600_000,
		},
		Limits: Limits{
			ExecutionsProvider: 4,
			JobsSession:        16,
			JobsGlobal:         64,
			PTYsWorkspace:      8,
			PTYsGlobal:         16,
			Inbox:              100,
			SubagentDepth:      1,
			SubagentFanOut:     4,
		},
		Snapshot: SnapshotSettings{
			Enabled: &enabled,
		},
		Retention: RetentionSettings{
			ToolOutputHours: 168,
		},
		ToolOutput: ToolOutputSettings{
			MaxLines:       2000,
			MaxBytes:       50 * 1024,
			RetentionHours: 168,
		},
	}
}

// Resolved is one immutable resolution. A turn pins the Revision string.
type Resolved struct {
	// Revision is the content-derived cfg_ identifier.
	Revision string `json:"revision"`
	// Scope is the resolution's highest authority: global for the global
	// resolution and project for a workspace resolution.
	Scope Scope `json:"scope"`
	// WorkspaceRoot is the canonical workspace root, empty for the global
	// resolution.
	WorkspaceRoot string `json:"-"`
	// Settings is the merged configuration.
	Settings Settings `json:"-"`
	// Discovered is every definition the sources scanned, before the
	// disabled list removed any. The settings pages list a disabled profile
	// from it, so the entry stays visible and can be re-enabled.
	Discovered []Definition `json:"-"`
	// Sources are the inputs that exist, in precedence order.
	Sources []Source `json:"sources"`
	// Diagnostics are the findings of the resolution.
	Diagnostics []Diagnostic `json:"diagnostics"`
	// Degraded reports a workspace whose project config could not load in
	// full. Startup continues and the global plus built-in values apply.
	Degraded bool `json:"degraded,omitempty"`
	// ResolvedAt is when the resolution ran.
	ResolvedAt time.Time `json:"-"`
}

// Event is one changed revision published to live clients.
type Event struct {
	Revision      string
	Scope         Scope
	WorkspaceRoot string
	Diagnostics   []Diagnostic
	At            time.Time
}
