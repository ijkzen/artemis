package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/mcp"
)

func TestModelNameIsProviderSafeAndPrefixed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		server, tool, want string
	}{
		{"docs", "search", "docs_search"},
		{"docs", "Search Files!", "docs_Search_Files"},
		{"my-server", "read_file", "my-server_read_file"},
		{"a", "b", "a_b"},
		// Runs of invalid characters collapse; leading and trailing runs are
		// trimmed from each part before the join.
		{"my server", "  tool  ", "my_server_tool"},
		{"srv", "a.b/c", "srv_a_b_c"},
	}
	for _, tc := range cases {
		got := mcp.ModelName(tc.server, tc.tool)
		if got != tc.want {
			t.Errorf("ModelName(%q, %q) = %q, want %q", tc.server, tc.tool, got, tc.want)
		}
		if strings.ContainsAny(got, " ./\\:") {
			t.Errorf("ModelName(%q, %q) = %q, not provider-safe", tc.server, tc.tool, got)
		}
	}
	// A tool whose whole name normalizes away is skipped rather than exposed
	// with a meaningless name.
	for _, pair := range [][2]string{{"", ""}, {"srv", "..."}, {"...", "!!!"}} {
		if got := mcp.ModelName(pair[0], pair[1]); got != "" {
			t.Errorf("ModelName(%q, %q) = %q, want an empty (skipped) name", pair[0], pair[1], got)
		}
	}
}

func TestModelNameHashesLongNames(t *testing.T) {
	t.Parallel()

	server := strings.Repeat("s", 40)
	tool := strings.Repeat("t", 40)
	got := mcp.ModelName(server, tool)
	if len(got) > mcp.MaxToolNameBytes {
		t.Fatalf("len(%q) = %d, want at most %d", got, len(got), mcp.MaxToolNameBytes)
	}
	if !strings.HasPrefix(got, strings.Repeat("s", 40)+"_"+strings.Repeat("t", 14)) {
		t.Errorf("ModelName = %q, want a 55-byte prefix of the joined name", got)
	}
	if got[len(got)-9] != '_' {
		t.Errorf("ModelName = %q, want a 9-byte _hash suffix", got)
	}
	// The suffix is stable for the pair and differs from another pair.
	if again := mcp.ModelName(server, tool); again != got {
		t.Errorf("ModelName is not stable: %q then %q", got, again)
	}
	if other := mcp.ModelName(server, tool+"x"); other == got {
		t.Errorf("distinct tools share the name %q", got)
	}
}

func TestAssignNamesDisambiguatesCollisions(t *testing.T) {
	t.Parallel()

	// Both pairs normalize to "a_b_c": ("a.b", "c") and ("a", "b.c").
	pairs := []mcp.Pair{{Server: "a.b", Tool: "c"}, {Server: "a", Tool: "b.c"}}
	names := mcp.AssignNames(pairs)
	first, second := names[pairs[0]], names[pairs[1]]
	if first == "" || second == "" {
		t.Fatalf("names = %+v, want both assigned", names)
	}
	if first == second {
		t.Fatalf("both pairs map to %q", first)
	}
	if len(first) > mcp.MaxToolNameBytes || len(second) > mcp.MaxToolNameBytes {
		t.Errorf("names %q and %q exceed the byte cap", first, second)
	}
	// Assignment is independent of input order.
	reversed := mcp.AssignNames([]mcp.Pair{pairs[1], pairs[0]})
	if reversed[pairs[0]] != first || reversed[pairs[1]] != second {
		t.Errorf("reversed assignment = %+v, want %q and %q", reversed, first, second)
	}
	// A pair with no collision keeps its plain name.
	single := mcp.AssignNames([]mcp.Pair{{Server: "docs", Tool: "search"}, pairs[0], pairs[1]})
	if single[pairs[0]] == "" || single[pairs[1]] == "" {
		t.Errorf("assigned = %+v, want the collision group resolved", single)
	}
	if got := mcp.AssignNames([]mcp.Pair{{Server: "docs", Tool: "search"}}); got[mcp.Pair{Server: "docs", Tool: "search"}] != "docs_search" {
		t.Errorf("uncollided name = %q, want docs_search", got[mcp.Pair{Server: "docs", Tool: "search"}])
	}
}

func TestDefinitionHashCoversNameDescriptionAndSchema(t *testing.T) {
	t.Parallel()

	schema := json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)
	base := mcp.DefinitionHash("docs_search", "Search the docs", schema)

	if again := mcp.DefinitionHash("docs_search", "Search the docs", schema); again != base {
		t.Fatalf("DefinitionHash is not stable: %q then %q", base, again)
	}
	// Key order inside the schema does not change the hash: the canonical form
	// sorts object keys.
	reordered := json.RawMessage(`{"properties":{"q":{"type":"string"}},"type":"object"}`)
	if got := mcp.DefinitionHash("docs_search", "Search the docs", reordered); got != base {
		t.Errorf("schema key order changed the hash: %q, want %q", got, base)
	}
	// Each component changes the hash.
	for _, changed := range []string{
		mcp.DefinitionHash("docs_search2", "Search the docs", schema),
		mcp.DefinitionHash("docs_search", "Search the docs!", schema),
		mcp.DefinitionHash("docs_search", "Search the docs", json.RawMessage(`{"type":"string"}`)),
	} {
		if changed == base {
			t.Errorf("a changed definition kept the hash %q", base)
		}
	}
	if len(base) != 64 {
		t.Errorf("hash = %q, want 64 hex characters", base)
	}
}
