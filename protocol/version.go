package protocol

import (
	"strconv"
	"strings"
)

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

// MajorVersion returns the major component of a major.minor version string,
// reporting false when the input carries no positive major.
func MajorVersion(v string) (int, bool) {
	major, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(major)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// DefaultAgentID is the built-in agent profile a session runs when no explicit
// agent was chosen. Built-in profiles themselves land with the definitions
// ticket; until then every session and child session runs this profile.
const DefaultAgentID = "build"

// Capability names a server advertises in GET /meta. A client checks a
// capability before calling endpoints that depend on it.
const (
	CapabilityWorktrees      = "worktrees"
	CapabilitySnapshots      = "snapshots"
	CapabilityCompaction     = "compaction"
	CapabilityMCP            = "mcp"
	CapabilitySkills         = "skills"
	CapabilityCommands       = "commands"
	CapabilityAttachments    = "attachments"
	CapabilityJobs           = "jobs"
	CapabilityPTY            = "pty"
	CapabilitySessionExport  = "sessionExport"
	CapabilitySessionImport  = "sessionImport"
	CapabilityCredentials    = "credentials"
	CapabilityPairing        = "pairing"
	CapabilityConfig         = "config"
	CapabilityProviders      = "providers"
	CapabilityModels         = "models"
	CapabilityMultiWorkspace = "multiWorkspace"
	CapabilityProjectRoots   = "projectRoots"
	CapabilityRelay          = "relay"
	CapabilityAutomations    = "automations"
	CapabilityKanban         = "kanban"
)
