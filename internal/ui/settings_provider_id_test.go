package ui

import (
	"strings"
	"testing"
)

// The add form asks for a name, never an ID: the ID is a slug of the name so
// the user cannot invent an invalid or duplicate key by hand.
func TestProviderIDBaseFollowsTheName(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, want string }{
		{"My gateway", "my-gateway"},
		{"  OpenAI  ", "openai"},
		{"A.B/c:d", "a-b-c-d"},
		{"智谱 GLM", "glm"},
		{"我的网关", "provider"},
		{"", "provider"},
		{"---", "provider"},
	}
	for _, tc := range cases {
		if got := providerIDBase(tc.name); got != tc.want {
			t.Errorf("providerIDBase(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A long name still leaves room for a collision suffix inside the server's
// 64-character ID limit, and keeps the characters the server accepts.
func TestProviderIDBaseFitsTheServerPattern(t *testing.T) {
	t.Parallel()
	base := providerIDBase(strings.Repeat("Very long name! ", 20))
	if len(base) > providerIDSeedLimit {
		t.Fatalf("seed %q is %d bytes, over the %d-byte limit", base, len(base), providerIDSeedLimit)
	}
	if strings.HasSuffix(base, "-") {
		t.Fatalf("seed %q ends in a hyphen", base)
	}
	for _, r := range base {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			t.Fatalf("seed %q carries %q, which the server refuses", base, r)
		}
	}
	if candidate := providerIDCandidate(base, map[string]bool{base: true}, 0); len(candidate) > 64 ||
		!strings.HasPrefix(candidate, base+"-") {
		t.Fatalf("collision candidate %q does not fit the ID shape", candidate)
	}
}

// A taken ID moves to the next numeric suffix, including one the server
// refused after the list snapshot was read.
func TestProviderIDCandidateSkipsTakenIDs(t *testing.T) {
	t.Parallel()
	if got := providerIDCandidate("free", map[string]bool{}, 0); got != "free" {
		t.Errorf("a free seed = %q, want the seed itself", got)
	}
	taken := map[string]bool{"gateway": true, "gateway-2": true}
	if got := providerIDCandidate("gateway", taken, 0); got != "gateway-3" {
		t.Errorf("a taken seed = %q, want gateway-3", got)
	}
	if got := providerIDCandidate("free", map[string]bool{}, 1); got != "free-2" {
		t.Errorf("a retry after the server refused the base = %q, want free-2", got)
	}
	taken["gateway-3"] = true
	if got := providerIDCandidate("gateway", taken, 1); got != "gateway-4" {
		t.Errorf("a retry past a refused candidate = %q, want gateway-4", got)
	}
}
