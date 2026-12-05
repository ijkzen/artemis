package protocol

// Valid reports whether t is a compaction trigger this protocol version
// defines. The trigger values themselves are generated from the OpenAPI
// schema; this hand-written helper keeps validation in one place.
func (t CompactionTrigger) Valid() bool {
	switch t {
	case CompactionTriggerAuto, CompactionTriggerOverflow, CompactionTriggerManual:
		return true
	}
	return false
}
