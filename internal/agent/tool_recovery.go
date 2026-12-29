package agent

import (
	"fmt"

	"github.com/ijkzen/artemis/internal/provider"
)

// committedRecoveryPolicy classifies a tool-started attempt's tool ledger for
// P1-3 committed-result stream recovery. Only recoveryPolicyRecoverable may
// auto-continue the model stream from committed tool results.
type committedRecoveryPolicy int

const (
	// recoveryPolicyIneligible covers non-read-only/mutation/shell tools, custom
	// same-name tools without ReadOnly, execute.before rename risk, invalid
	// tool arguments, or partially started tool.called batches. Policy: fail
	// terminal without automatic re-run; committed results stay paired; model
	// and user are told results were not auto-resumed (manual review before
	// repeating side-effecting work).
	recoveryPolicyIneligible committedRecoveryPolicy = iota
	// recoveryPolicyPartialUnsettled covers all-read-only calls where at least
	// one started slot did NOT settle cleanly before cancellation (it ended
	// aborted / outcome_unknown, or its durable terminal failed to write).
	// Policy: aborted/unknown results are NEVER washed into "safe settled"
	// recovery; fail terminal with a distinct partial/unknown note and keep
	// existing committed results paired. (Model/user may follow up next turn;
	// runtime itself never re-executes the batch.)
	recoveryPolicyPartialUnsettled
	// recoveryPolicyRecoverable means every emitted tool call has a durable
	// tool.called, resolves to an explicit read-only built-in tool with valid
	// JSON input and no execute.before rename hook, and committed a real durable
	// terminal result (tool.success or genuine non-aborted failure) BEFORE
	// grace/cancel closed it. Recovery rate target on this policy is 100% within
	// retry budget with zero runtime re-executions of old tools.
	recoveryPolicyRecoverable
)

// classifyCommittedRecovery evaluates an attempt's tool slots (after stop()
// has settled their terminal accounting) against `calls` (the tool calls the
// stream emitted for this attempt). Returns policy plus cleanly-settled count
// and total slot count for diagnostics.
func (r *Runtime) classifyCommittedRecovery(attemptTools *stepTools, calls []provider.ToolCall) (committedRecoveryPolicy, int, int) {
	total := attemptTools.len()
	if total == 0 || total != len(calls) || r.opts.Tools == nil {
		return recoveryPolicyIneligible, 0, total
	}

	allReadOnly := true
	clean := 0
	for i, slot := range attemptTools.slots {
		call := calls[i]
		if !r.opts.Tools.SafeForCommittedRecovery(attemptTools.env, call.Name, []byte(call.Input)) {
			allReadOnly = false
		}
		if slot.isCleanlySettled() {
			clean++
		}
	}
	if !allReadOnly {
		return recoveryPolicyIneligible, clean, total
	}
	if clean != total {
		return recoveryPolicyPartialUnsettled, clean, total
	}
	return recoveryPolicyRecoverable, clean, total
}

// isCleanlySettled reports whether this slot durably committed its own real
// terminal result (not grace-close outcome_unknown, not a cancelled `aborted`
// terminal, and not a failed store append with no durable fact). Reading under
// slot.mu is safe even while stragglers still exist in sibling slots.
func (s *toolRunSlot) isCleanlySettled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.durableWritten && !s.closedUnknown && s.failureType != "aborted"
}

// committedRecoveryNote builds the explicit failure-message suffix used when a
// tool-started stream fails without auto recovery, so "断流发生在已有工具之后"
// is never conflated with an ordinary pre-tool provider error or washed into
// safe completion. `code` is intentionally left unchanged for API stability.
func committedRecoveryNote(policy committedRecoveryPolicy, clean, total int, retryBudgetLeft bool) string {
	switch {
	case policy == recoveryPolicyRecoverable && !retryBudgetLeft:
		return fmt.Sprintf(" (stream failed after %d cleanly settled read-only tool result(s); recovery retry budget exhausted; committed results kept paired and no tools re-run)", total)
	case policy == recoveryPolicyPartialUnsettled:
		return fmt.Sprintf(" (stream interrupted after partial/uncertain tool settlement: %d of %d read-only calls cleanly settled, others aborted or outcome_unknown; not treated as safe committed-result recovery and no tools re-run; review state before retrying)", clean, total)
	case policy == recoveryPolicyRecoverable:
		return " (stream failed after settled read-only tool results; committed results kept paired and no tools re-run)"
	default:
		return fmt.Sprintf(" (stream interrupted after %d tool call(s) that are not all verified read-only/idempotent or fully announced; committed results kept paired and runtime did not re-run tools — review side effects before retrying)", total)
	}
}
