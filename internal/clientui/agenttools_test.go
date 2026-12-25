package clientui_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestAgentInGroupMatchesOpenCodeSelectors pins OpenCode V2's mode semantics:
// primary selectors accept everything except "subagent", subagent candidates
// accept everything except "primary", so "all" (and empty) belongs to both.
func TestAgentInGroupMatchesOpenCodeSelectors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mode                 string
		wantPrimary, wantSub bool
	}{
		{mode: "primary", wantPrimary: true, wantSub: false},
		{mode: "subagent", wantPrimary: false, wantSub: true},
		{mode: "all", wantPrimary: true, wantSub: true},
		{mode: "", wantPrimary: true, wantSub: true},
	}
	for _, tc := range cases {
		if got := clientui.AgentInGroup(tc.mode, clientui.AgentGroupPrimary); got != tc.wantPrimary {
			t.Errorf("AgentInGroup(%q, primary) = %v, want %v", tc.mode, got, tc.wantPrimary)
		}
		if got := clientui.AgentInGroup(tc.mode, clientui.AgentGroupSubagent); got != tc.wantSub {
			t.Errorf("AgentInGroup(%q, subagent) = %v, want %v", tc.mode, got, tc.wantSub)
		}
	}
}

// TestToolsBadgeSummaryUsesEffectiveTools protects the bug where every row
// showed "All tools" because the badge read only the nil allowlist: the server
// summary now drives the label, deny-only removals drop "all", and an explicit
// empty allowlist is never mistaken for "all".
func TestToolsBadgeSummaryUsesEffectiveTools(t *testing.T) {
	t.Parallel()

	full := []string{"read", "edit", "shell"}
	cases := []struct {
		name       string
		summarySet bool
		allTools   bool
		effective  []string
		configured []string
		wantKind   string
		wantCount  int
	}{
		{name: "all inventory advertised", summarySet: true, allTools: true, effective: full, wantKind: clientui.ToolsBadgeAll, wantCount: 3},
		{name: "deny-only removal is not all", summarySet: true, allTools: false, effective: []string{"read", "shell"}, configured: nil, wantKind: clientui.ToolsBadgeCount, wantCount: 2},
		{name: "explore narrow allowlist", summarySet: true, allTools: false, effective: []string{"glob", "grep", "read"}, wantKind: clientui.ToolsBadgeCount, wantCount: 3},
		{name: "no tools advertised", summarySet: true, allTools: false, effective: []string{}, configured: []string{}, wantKind: clientui.ToolsBadgeNone},
		{name: "allTools flag with empty list is not all", summarySet: true, allTools: true, effective: nil, wantKind: clientui.ToolsBadgeNone},
		{name: "legacy fixture nil allowlist", summarySet: false, configured: nil, wantKind: clientui.ToolsBadgeAll},
		{name: "legacy fixture explicit empty allowlist", summarySet: false, configured: []string{}, wantKind: clientui.ToolsBadgeNone},
		{name: "legacy fixture custom list", summarySet: false, configured: []string{"read", "edit"}, wantKind: clientui.ToolsBadgeCount, wantCount: 2},
	}
	for _, tc := range cases {
		kind, count := clientui.ToolsBadgeSummary(tc.summarySet, tc.allTools, tc.effective, tc.configured)
		if kind != tc.wantKind || count != tc.wantCount {
			t.Errorf("%s: ToolsBadgeSummary = (%q, %d), want (%q, %d)", tc.name, kind, count, tc.wantKind, tc.wantCount)
		}
	}
}
