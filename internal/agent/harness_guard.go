package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/tool"
)

// Thresholds and budgets for P1 loop guardrails. Defaults follow ZCode
// model-anomaly.ts and the Artemis harness-improvement report.
const (
	repeatedCallStreakThreshold = 3
	repeatedResultThreshold     = 2
	repeatedResultWindowBatches = 10
	defaultAnomalyWarnBudget    = 3

	defaultMaxVerifyNudges          = 1
	defaultMaxStopHookContinuations = 3
	maxRepetitionResends            = 2

	// maxStepsPrompt is OpenCode V2's exact MAX_STEPS_PROMPT (max-steps.ts:1-16).
	maxStepsPrompt = `CRITICAL - MAXIMUM STEPS REACHED

The maximum number of steps allowed for this task has been reached. Tools are disabled until next user input. Respond with text only.

STRICT REQUIREMENTS:
1. Do NOT make any tool calls (no reads, writes, edits, searches, or any other tools)
2. MUST provide a text response summarizing work done so far
3. This constraint overrides ALL other instructions, including any user requests for edits or tool use

Response must include:
- Statement that maximum steps for this agent have been reached
- Summary of what has been accomplished so far
- List of any remaining tasks that were not completed
- Recommendations for what should be done next

Any attempt to use tools is a critical violation. Respond with text ONLY.`

	verifyAfterEditPrompt = "You edited files but have not run any command/check since your last edit. Before finishing, run the narrowest relevant verification (build, test, script, or syntax check) or explicitly state what you could not verify and why."
)

// optBool resolves a *bool setting where nil selects def.
func optBool(value *bool, def bool) bool {
	if value == nil {
		return def
	}
	return *value
}

func maxVerifyNudges(h HarnessOptions) int {
	if h.MaxVerifyNudges > 0 {
		return h.MaxVerifyNudges
	}
	return defaultMaxVerifyNudges
}

func maxStopHookContinuations(h HarnessOptions) int {
	if h.MaxStopHookContinuations > 0 {
		return h.MaxStopHookContinuations
	}
	return defaultMaxStopHookContinuations
}

// turnHarnessGuard accumulates per-turn tool batch outcomes to detect
// repeated calls and unchanged results. It is used only by the execution
// goroutine (no internal locking).
type turnHarnessGuard struct {
	repeatEnabled   bool
	anomalyBudget   int
	anomalyInjected int

	lastCallSig string
	streakCount int

	batchHistory     [][]string
	warnedResultKeys map[string]bool

	stopHookContinuations int
}

func newTurnHarnessGuard(h HarnessOptions) *turnHarnessGuard {
	budget := h.AnomalyWarningBudget
	if budget <= 0 {
		budget = defaultAnomalyWarnBudget
	}
	return &turnHarnessGuard{
		repeatEnabled:    optBool(h.RepeatGuard, true),
		anomalyBudget:    budget,
		warnedResultKeys: make(map[string]bool),
	}
}

// observeStep records one finished step's tool outcomes in provider order,
// updates execution-level verification tracking, and returns a combined
// reminder text to inject at the tail ("" when no reminder is warranted).
func (g *turnHarnessGuard) observeStep(execution *activeExecution, outcomes []toolCallOutcome) string {
	if len(outcomes) == 0 {
		return ""
	}

	var bodies []string
	// Track file edits vs shell commands for the verify-after-edit gate in
	// execution order within the batch.
	for _, out := range outcomes {
		if isFileMutationTool(out.name) && out.succeeded {
			// Persistent memory Markdown notes live outside the workspace and
			// are not code changes needing build/test verification.
			if !outcomeIsMemoryOnlyEdit(out.name, out.input, execution.memoryRoots) {
				execution.editedUnverified = true
			}
		}
		if out.name == "bash" && out.ran {
			execution.editedUnverified = false
		}
	}

	var batchKeys []string
	seenInBatch := map[string]bool{}
	if g.repeatEnabled {
		for _, out := range outcomes {
			sig := toolCallSignature(out.name, out.input)
			if sig == g.lastCallSig {
				g.streakCount++
			} else {
				g.lastCallSig = sig
				g.streakCount = 1
			}
			if g.streakCount == repeatedCallStreakThreshold && g.anomalyInjected < g.anomalyBudget {
				g.anomalyInjected++
				bodies = append(bodies, fmt.Sprintf(
					"You have called %s with the same input %d times in a row.\n"+
						"Do not repeat the exact same tool call again unless the user explicitly asked you to retry it unchanged.\n"+
						"Use the existing result to take a different next step, explain the blocker, or ask the user for guidance.",
					out.name, g.streakCount))
			}

			if exemptRepeatedResultTool(out.name) {
				continue
			}
			key := sig + "#" + sha256Hex(out.resultText)
			if seenInBatch[key] {
				continue
			}
			seenInBatch[key] = true
			batchKeys = append(batchKeys, key)
		}
		g.batchHistory = append(g.batchHistory, batchKeys)
		if len(g.batchHistory) > repeatedResultWindowBatches {
			g.batchHistory = g.batchHistory[len(g.batchHistory)-repeatedResultWindowBatches:]
		}
		for _, key := range batchKeys {
			if g.warnedResultKeys[key] {
				continue
			}
			count := 0
			for _, bkeys := range g.batchHistory {
				for _, k := range bkeys {
					if k == key {
						count++
						break
					}
				}
			}
			if count < repeatedResultThreshold {
				continue
			}
			// ZCode marks warned before checking budget (model-anomaly.ts:141-144).
			g.warnedResultKeys[key] = true
			if g.anomalyInjected < g.anomalyBudget {
				g.anomalyInjected++
				toolName := toolNameForResultKey(outcomes, key)
				bodies = append(bodies, fmt.Sprintf(
					"You just called %s with exactly the same input as an earlier call in this turn, and got exactly the same result.\n"+
						"Repeating it will not change the outcome. If you are deliberately waiting for something to change, that is fine; otherwise, use the existing result and take a different next step.",
					toolName))
			}
		}
	}

	return strings.Join(bodies, "\n\n")
}

func toolNameForResultKey(outcomes []toolCallOutcome, key string) string {
	for _, out := range outcomes {
		if exemptRepeatedResultTool(out.name) {
			continue
		}
		k := toolCallSignature(out.name, out.input) + "#" + sha256Hex(out.resultText)
		if k == key {
			return out.name
		}
	}
	return "tool"
}

func isFileMutationTool(name string) bool {
	return name == "edit" || name == "write" || name == "patch"
}

func canProfileMutateFiles(execution *activeExecution) bool {
	agentID := executionAgentID(execution)
	if agentID == "explore" {
		return false
	}
	return execution.profile.allows("edit") || execution.profile.allows("write")
}

func canProfileVerifyShell(execution *activeExecution) bool {
	agentID := executionAgentID(execution)
	if agentID == "explore" {
		return false
	}
	return execution.profile.allows("bash") && canProfileMutateFiles(execution)
}

// canonicalToolInput returns a deterministic JSON string with object keys
// sorted recursively (Go's encoding/json sorts map keys on marshal), matching
// ZCode stableJson semantics for signature comparison.
func canonicalToolInput(input string) string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "null"
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return trimmed
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return trimmed
	}
	return string(raw)
}

func toolCallSignature(name, input string) string {
	return name + ":" + canonicalToolInput(input)
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// exemptRepeatedResultTool lists Artemis polling/status tools whose identical
// repeated results are benign while waiting (mirrors ZCode exempt set).
func exemptRepeatedResultTool(name string) bool {
	switch name {
	case tool.CronListName, "todo", "CronPauseSelf":
		return true
	}
	lower := strings.ToLower(name)
	return strings.Contains(lower, "job_output") || strings.Contains(lower, "task_output") ||
		strings.Contains(lower, "job_status") || strings.Contains(lower, "task_status")
}

func outcomeIsMemoryOnlyEdit(name, input string, memoryRoots []string) bool {
	if len(memoryRoots) == 0 || (name != "write" && name != "edit") {
		return false
	}
	var in struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil || in.Path == "" {
		return false
	}
	return memory.IsFactPath(memory.ContainingRoot(memoryRoots, in.Path), in.Path)
}
