package version_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/version"
)

// Invariant: build versions injected by `make build`/`make app` (dev
// `0.0.0-dev+<describe>` or tag-derived `x.y.z` without leading v) parse
// through AtLeast so the handshake's minimum-client gate accepts them,
// while bare commit hashes or v-prefixed strings do not.
func TestBuildVersionStringsPassAtLeastForHandshake(t *testing.T) {
	t.Parallel()
	cases := []struct {
		candidate, minimum string
		want               bool
	}{
		{"0.0.0-dev+97531c3-dirty", "0.0.0", true},
		{"0.0.0-dev+97531c3", "0.0.0", true},
		{"1.2.3-rc.1+build.7", "1.2.3", true},
		{"1.2.3", "1.2.0", true},
		{"97531c3", "0.0.0", false}, // bare git hash is not a version
		{"v1.2.3", "1.0.0", false},  // leading v must be stripped before -X
	}
	for _, tc := range cases {
		if got := version.AtLeast(tc.candidate, tc.minimum); got != tc.want {
			t.Errorf("AtLeast(%q, %q) = %v, want %v", tc.candidate, tc.minimum, got, tc.want)
		}
	}
}
