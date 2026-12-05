package protocol

// Protocol v1 constants. Clients read these values from GET /meta and refuse a
// server whose major version differs or whose client version is below the
// minimum.
const (
	// ProtocolVersion is the major.minor wire protocol version.
	ProtocolVersion = "1.0"
	// MinClientVersion is the oldest client allowed to connect. It is the
	// minimum client version reported by GET /meta as minClientVersion.
	MinClientVersion = "0.0.0"
	// EventSchemaVersion is the version of the durable event schema.
	EventSchemaVersion int64 = 1
)

// Capability names a server advertises in GET /meta. A client checks a
// capability before calling endpoints that depend on it.
const (
	CapabilityWorktrees      = "worktrees"
	CapabilitySnapshots      = "snapshots"
	CapabilityCompaction     = "compaction"
	CapabilityRevert         = "revert"
	CapabilityMCP            = "mcp"
	CapabilitySkills         = "skills"
	CapabilityCommands       = "commands"
	CapabilityAttachments    = "attachments"
	CapabilityJobs           = "jobs"
	CapabilityPTY            = "pty"
	CapabilityMultiWorkspace = "multiWorkspace"
	CapabilityRelay          = "relay"
)
