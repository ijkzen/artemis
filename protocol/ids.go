package protocol

import "regexp"

// ID prefixes. A prefixed ID is a stable, non-secret identifier; the prefix
// names the aggregate and the suffix is a UUIDv7.
const (
	PrefixWorkspace  = "ws_"
	PrefixSession    = "ses_"
	PrefixMessage    = "msg_"
	PrefixEvent      = "evt_"
	PrefixPermission = "per_"
	PrefixToolCall   = "call_"
	PrefixQuestion   = "qst_"
	PrefixJob        = "job_"
	PrefixPTY        = "pty_"
	PrefixAttachment = "att_"
	PrefixDevice     = "dev_"
	PrefixRule       = "rule_"
	PrefixTodo       = "todo_"
)

var prefixedIDPattern = regexp.MustCompile(
	`^(?:ws|ses|msg|evt|per|call|qst|job|pty|att|dev|rule|todo)_` +
		`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
)

// ValidID reports whether id is a known prefix followed by a lowercase UUIDv7.
// It checks shape only; IDs are not secrets and carry no authority.
func ValidID(id string) bool {
	return prefixedIDPattern.MatchString(id)
}
