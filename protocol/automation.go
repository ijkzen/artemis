package protocol

import (
	"strconv"
	"strings"
)

// AutomationRunID builds a scheduled run ID: "<automationID>:<scheduledAtMs>".
// The format is the single source of truth shared by the scheduler, the agent
// runtime, and transcript origin rendering.
func AutomationRunID(automationID string, scheduledAtMs int64) string {
	return automationID + ":" + strconv.FormatInt(scheduledAtMs, 10)
}

// ManualAutomationRunID builds a manual run ID:
// "<automationID>:manual:<runID>".
func ManualAutomationRunID(automationID, runID string) string {
	return automationID + ":manual:" + runID
}

// AutomationIDFromRunID parses an automation run ID and returns its owning
// automation ID. It accepts the scheduled and manual forms only; anything
// else reports false.
func AutomationIDFromRunID(runID string) (string, bool) {
	separator := strings.Index(runID, ":")
	if separator <= 0 {
		return "", false
	}
	automationID := runID[:separator]
	rest := runID[separator+1:]
	if strings.HasPrefix(rest, "manual:") {
		if len(rest) == len("manual:") {
			return "", false
		}
		return automationID, true
	}
	if rest == "" {
		return "", false
	}
	scheduledAt, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || scheduledAt <= 0 {
		return "", false
	}
	return automationID, true
}
