package clientcore

import (
	"fmt"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// The UI layers reach protocol through clientcore, not directly (ADR-0007),
// and the desktop and mobile shells are forbidden to import the protocol
// package. The few protocol kinds their calls must name are re-exported here
// unchanged, together with the two conversions their wiring needs.

// Link kinds name the typed connection path a registry entry stores. The
// values are the protocol's own.
const (
	LinkManaged = protocol.ServerLinkKindManaged
	LinkDirect  = protocol.ServerLinkKindDirect
	LinkRelay   = protocol.ServerLinkKindRelay
)

// ServerLinkKind is the typed connection path a registry entry stores,
// re-exported so the shells hold links without holding the wire package's
// types.
type ServerLinkKind = protocol.ServerLinkKind

// InboxDelivery is the protocol's inbox delivery kind, re-exported so the
// UI layers name it through clientcore.
type InboxDelivery = protocol.InboxDelivery

// Decision is the protocol's permission decision, re-exported so the UI
// layers name it through clientcore.
type Decision = protocol.PermissionDecision

// Decision kinds name how a pending approval is answered. Zero is not a
// decision: ReplyPermission refuses it.
const (
	DecisionOnce   = protocol.PermissionDecisionOnce
	DecisionAlways = protocol.PermissionDecisionAlways
	DecisionReject = protocol.PermissionDecisionReject
)

// AttachmentRef is the protocol's attachment reference, re-exported so the
// UI layers name it through clientcore.
type AttachmentRef = protocol.AttachmentRef

// The assistant message's content parts, re-exported so the UI layers that
// render them name them through clientcore.
type (
	// Attachment is one file a message carries.
	Attachment = protocol.Attachment
	// ExecutionState is one agent execution's state and timing.
	ExecutionState = protocol.ExecutionState
	// ToolCall is one tool call with its terminal state and result.
	ToolCall = protocol.ToolCall
	// ToolContent is one part of a tool call's result.
	ToolContent = protocol.ToolContent
	// MessageReasoning is one recorded reasoning artifact's display text.
	MessageReasoning = protocol.MessageReasoning
	// PermissionRequest is one pending approval.
	PermissionRequest = protocol.PermissionRequest
	// PermissionResource is one resource an approval asks about.
	PermissionResource = protocol.PermissionResource
	// Question is one pending question set.
	Question = protocol.Question
	// QuestionPrompt is one prompt of a question set.
	QuestionPrompt = protocol.QuestionPrompt
	// TodoItem is one item of the session todo list.
	TodoItem = protocol.TodoItem
	// TodoStatus is one state of a session todo item.
	TodoStatus = protocol.TodoStatus
	// WorkspaceFileList is one page of a directory listing.
	WorkspaceFileList = protocol.WorkspaceFileList
	// WorkspaceFileContent is one page of a file's text.
	WorkspaceFileContent = protocol.WorkspaceFileContent
	// PTYList is one page of a workspace's PTYs.
	PTYList = protocol.PTYList
	// JobSummary is one background job in a session's list.
	JobSummary = protocol.JobSummary
	// JobDetail is one background job with its bounded output.
	JobDetail = protocol.JobDetail
	// Worktree is one Artemis-created Git worktree.
	Worktree = protocol.Worktree
	// Session is one session summary in the server's session list.
	Session = protocol.Session
	// Workspace is one project with 0..n roots and a stable ID.
	Workspace = protocol.Workspace
	// WorkspaceRoot is one project root directory.
	WorkspaceRoot = protocol.WorkspaceRoot
	// PrepareWorkspaceSessionResponse is a prepared draft primary directory.
	PrepareWorkspaceSessionResponse = protocol.PrepareWorkspaceSessionResponse
	// UpdateWorkspaceRequest is one optimistic workspace update.
	UpdateWorkspaceRequest = protocol.UpdateWorkspaceRequest
	// CreateWorkspaceRequest is one multi-root or single-root project create.
	CreateWorkspaceRequest = protocol.CreateWorkspaceRequest
	// WorkspaceOverview is a workspace and its managed-work counts.
	WorkspaceOverview = protocol.WorkspaceOverview
	// ServerDirectoryList is one server directory-browser page.
	ServerDirectoryList = protocol.ServerDirectoryList
	// ServerDirectoryEntry is one folder in a directory-browser page.
	ServerDirectoryEntry = protocol.ServerDirectoryEntry
	// MoveSessionRequest is the session-move request the connection posts.
	MoveSessionRequest = protocol.MoveSessionRequest
)

// Delivery kinds name how a prompt enters the inbox: steer is consumed at
// the next step boundary of a running execution, queue waits until it ends.
// Zero PromptInput delivery is queue.
const (
	DeliverySteer = protocol.InboxDeliverySteer
	DeliveryQueue = protocol.InboxDeliveryQueue
)

// IDs builds a session-ID slice for the core's focus APIs, so a UI can call
// them from values it read off clientcore types without naming the protocol
// package.
func IDs(values ...protocol.ID) []protocol.ID { return values }

// ParseID converts a raw string into a session ID for the core's session
// APIs, the way the UI layers name it through clientcore.
func ParseID(raw string) protocol.ID { return protocol.ID(raw) }

// WorkspaceLastModel reads a workspace's remembered last manual model pair
// (`provider/model` or `provider/model#variant`) from the synced workspace
// list, or "" when the workspace or pair is unknown.
func WorkspaceLastModel(workspaces []protocol.Workspace, id string) string {
	for _, workspace := range workspaces {
		if string(workspace.ID) == id {
			return workspace.Model.Or("")
		}
	}
	return ""
}

// ID is the protocol's resource ID, re-exported so the UI layers name it
// through clientcore.
type ID = protocol.ID

// LooseWorkspaceID is the reserved workspace that holds loose tasks, the
// sessions the user starts without binding them to a project. The server
// keeps it out of the workspace listing, so shells show its sessions in a
// separate Tasks section.
const LooseWorkspaceID ID = protocol.LooseWorkspaceID

// IsLooseWorkspace reports whether id names the loose-task workspace.
func IsLooseWorkspace(id ID) bool { return protocol.IsLooseWorkspace(string(id)) }

// UpdateWorkspaceName builds an optimistic display-name update.
func UpdateWorkspaceName(baseRevision int64, name string) protocol.UpdateWorkspaceRequest {
	return protocol.UpdateWorkspaceRequest{BaseRevision: baseRevision, Name: protocol.NewOptString(name)}
}

// UpdateWorkspaceRoot builds an optimistic root relocation.
func UpdateWorkspaceRoot(baseRevision int64, root string) protocol.UpdateWorkspaceRequest {
	return protocol.UpdateWorkspaceRequest{BaseRevision: baseRevision, Root: protocol.NewOptString(root)}
}

// UpdateSessionModel builds the connection's request that applies a
// session's durable model selection, so the UI layers name neither the
// request nor the protocol package.
func UpdateSessionModel(model string) *protocol.UpdateSessionRequest {
	return &protocol.UpdateSessionRequest{Model: protocol.NewOptString(model)}
}

// UpdateSessionAgent builds the connection's request that applies a
// session's durable agent profile, the way UpdateSessionModel does for the
// model. An empty selection resets the session to the server's default
// profile.
func UpdateSessionAgent(agent string) *protocol.UpdateSessionRequest {
	return &protocol.UpdateSessionRequest{Agent: protocol.NewOptString(agent)}
}

// UpdateSessionTitle builds the connection's request that renames one
// session. An empty title clears the session's name.
func UpdateSessionTitle(title string) *protocol.UpdateSessionRequest {
	return &protocol.UpdateSessionRequest{Title: protocol.NewOptString(title)}
}

// MoveSessionIn builds the connection's request that moves one session into
// a worktree; MoveSessionToRoot moves it back to its workspace root. The
// wire request the root move sends carries no worktree.
func MoveSessionIn(worktree string) *protocol.MoveSessionRequest {
	return &protocol.MoveSessionRequest{WorktreeID: protocol.NewOptID(protocol.ID(worktree))}
}

// MoveSessionToRoot is the session-move request that names no worktree.
func MoveSessionToRoot() *protocol.MoveSessionRequest {
	return &protocol.MoveSessionRequest{}
}

// CreateSessionIn builds the connection's request that opens a session in
// a workspace, with an optional first title.
func CreateSessionIn(workspace protocol.ID, title string) *protocol.CreateSessionRequest {
	req := &protocol.CreateSessionRequest{WorkspaceID: workspace}
	if title != "" {
		req.Title = protocol.NewOptString(title)
	}
	return req
}

// ParsePin parses a canonical `sha256:` certificate fingerprint into the
// 32-byte digest a connection pins. The registry stores fingerprints as
// strings; the connection's TLS configuration needs the digest.
func ParsePin(fingerprint string) ([32]byte, error) {
	pin, err := protocol.ParseFingerprint(fingerprint)
	if err != nil {
		return pin, fmt.Errorf("clientcore: parse certificate fingerprint: %w", err)
	}
	return pin, nil
}

// StaticTokenSource adapts a fixed bearer token to the connection's token
// source, the way the managed child presents the state directory's local
// token.
func StaticTokenSource(token string) clientkit.TokenSource {
	return clientkit.StaticToken(token)
}

// DeviceMetadata is one paired device's reported facts, the shape the
// device list carries. The zero value reports nothing.
type DeviceMetadata struct {
	Os         string
	OsVersion  string
	Arch       string
	Hostname   string
	Model      string
	AppVersion string
	ClientKind string
}

// DeviceMetadataFromWire lowers the device list's optional metadata. An
// unset object reports nothing.
func DeviceMetadataFromWire(value protocol.OptDeviceMetadata) DeviceMetadata {
	metadata := value.Or(protocol.DeviceMetadata{})
	return DeviceMetadata{
		Os:         metadata.Os.Or(""),
		OsVersion:  metadata.OsVersion.Or(""),
		Arch:       metadata.Arch.Or(""),
		Hostname:   metadata.Hostname.Or(""),
		Model:      metadata.Model.Or(""),
		AppVersion: metadata.AppVersion.Or(""),
		ClientKind: string(metadata.ClientKind.Or("")),
	}
}

// ParseDeviceID builds the entry's device ID from its string form, so the
// shells never hold the wire package's types.
func ParseDeviceID(value string) protocol.ID {
	return protocol.ID(value)
}

// CapabilityRelay is the /meta capability a relay-configured server
// advertises: the gates the invite menu checks.
const CapabilityRelay = protocol.CapabilityRelay
