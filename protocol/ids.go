package protocol

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ID prefixes. A prefixed ID is a stable, non-secret identifier; the prefix
// names the aggregate and the suffix is a UUIDv7.
const (
	PrefixWorkspace     = "ws_"
	PrefixSession       = "ses_"
	PrefixMessage       = "msg_"
	PrefixEvent         = "evt_"
	PrefixPermission    = "per_"
	PrefixToolCall      = "call_"
	PrefixQuestion      = "qst_"
	PrefixJob           = "job_"
	PrefixPTY           = "pty_"
	PrefixAttachment    = "att_"
	PrefixDevice        = "dev_"
	PrefixRule          = "rule_"
	PrefixTodo          = "todo_"
	PrefixCompaction    = "cmp_"
	PrefixSnapshot      = "snp_"
	PrefixWorktree      = "wt_"
	PrefixAutomation    = "aut_"
	PrefixAutomationRun = "run_"
	PrefixKanbanBoard   = "kbd_"
	PrefixKanbanCard    = "kdc_"
)

// AutomationMessageSourcePrefix marks the Source field of a user message the
// scheduler admitted; the run ID follows the colon. It keeps automation
// prompts distinguishable from slash-command expansions on the wire.
const AutomationMessageSourcePrefix = "automation:"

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
	PrefixCompaction,
	PrefixSnapshot,
	PrefixWorktree,
	PrefixAutomation,
	PrefixAutomationRun,
	PrefixKanbanBoard,
	PrefixKanbanCard,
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

// maxIDCounter is the largest value of the 12-bit rand_a field, which this
// generator uses as a counter inside one millisecond.
const maxIDCounter = 1<<12 - 1

// idClock orders the IDs a process mints so they sort in creation order,
// including inside one millisecond, where the timestamp alone cannot separate
// them. It holds the millisecond stamped on the last ID and the counter
// inside it.
type idClock struct {
	mu  sync.Mutex
	ms  uint64
	seq uint16
}

// clock is this process's ID clock.
var clock idClock

// next returns the timestamp and counter of the next ID, taken at now. seed
// opens the counter when now is a later millisecond than the last ID's.
func (c *idClock) next(now uint64, seed uint16) (ms uint64, seq uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case now > c.ms:
		c.ms, c.seq = now, seed
	case c.seq == maxIDCounter:
		// The counter is full. Borrowing the next millisecond keeps the IDs
		// ordered and distinct; the timestamp runs ahead of the clock by
		// under a millisecond per overflow.
		c.ms, c.seq = c.ms+1, 0
	default:
		// The same millisecond, or the clock stepped back: continue from the
		// last position, so later IDs still sort after earlier ones.
		c.seq++
	}
	return c.ms, c.seq
}

// NewID returns a fresh identifier with the given prefix. The suffix is a
// UUIDv7 (RFC 9562): a 48-bit Unix millisecond timestamp followed by a
// counter and random bits. IDs minted by one process sort in creation order,
// even inside one millisecond; across a restart that holds whenever the
// clock has not stepped back. IDs are not secrets. NewID panics on an
// unknown prefix.
func NewID(prefix string) string {
	known := false
	for _, candidate := range idPrefixes {
		if candidate == prefix {
			known = true
			break
		}
	}
	if !known {
		panic("protocol: NewID with unknown prefix " + prefix)
	}

	var b [16]byte
	// crypto/rand.Read never returns an error; it crashes the program if the
	// system source fails.
	_, _ = rand.Read(b[:])
	ms, seq := clock.next(uint64(time.Now().UnixMilli()), binary.BigEndian.Uint16(b[6:8])&maxIDCounter)
	b[0], b[1], b[2] = byte(ms>>40), byte(ms>>32), byte(ms>>24)
	b[3], b[4], b[5] = byte(ms>>16), byte(ms>>8), byte(ms)
	b[6] = 0x70 | byte(seq>>8) // version 7, then the counter's high bits
	b[7] = byte(seq)
	b[8] = b[8]&0x3f | 0x80 // RFC 9562 variant

	// Format as 8-4-4-4-12 lowercase hex.
	return prefix +
		hex.EncodeToString(b[0:4]) + "-" +
		hex.EncodeToString(b[4:6]) + "-" +
		hex.EncodeToString(b[6:8]) + "-" +
		hex.EncodeToString(b[8:10]) + "-" +
		hex.EncodeToString(b[10:16])
}
