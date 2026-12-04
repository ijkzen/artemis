package protocol

import (
	"regexp"
	"strings"
)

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

// idPrefixes is the single list of known prefixes; the validation pattern is
// derived from it so the constants and the regex cannot drift.
var idPrefixes = []string{
	PrefixWorkspace,
	PrefixSession,
	PrefixMessage,
	PrefixEvent,
	PrefixPermission,
	PrefixToolCall,
	PrefixQuestion,
	PrefixJob,
	PrefixPTY,
	PrefixAttachment,
	PrefixDevice,
	PrefixRule,
	PrefixTodo,
}

// prefixedIDPattern mirrors api/openapi.yaml#/components/schemas/ID. Keep the
// UUID version and variant checks in sync with that pattern.
var prefixedIDPattern = buildPrefixedIDPattern()

func buildPrefixedIDPattern() *regexp.Regexp {
	alternatives := make([]string, len(idPrefixes))
	for i, prefix := range idPrefixes {
		alternatives[i] = regexp.QuoteMeta(prefix)
	}
	return regexp.MustCompile(
		`^(?:` + strings.Join(alternatives, "|") + `)` +
			`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
	)
}

// ValidID reports whether id is a known prefix followed by a lowercase UUIDv7.
// It checks shape only; IDs are not secrets and carry no authority.
func ValidID(id string) bool {
	return prefixedIDPattern.MatchString(id)
}
