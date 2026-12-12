package clientcore_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestSplitModelReference protects the wire split the composer's model picker
// reads: a variant survives, and the catalog's no-overlay spellings collapse
// to none.
func TestSplitModelReference(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reference, base, variant string
	}{
		{"openai/gpt-test", "openai/gpt-test", ""},
		{"openai/gpt-test#high", "openai/gpt-test", "high"},
		{"openai/gpt-test#default", "openai/gpt-test", ""},
		{"provider/model/with/slashes#low", "provider/model/with/slashes", "low"},
		{"", "", ""},
	}
	for _, c := range cases {
		base, variant := clientcore.SplitModelReference(c.reference)
		if base != c.base || variant != c.variant {
			t.Errorf("SplitModelReference(%q) = %q, %q, want %q, %q",
				c.reference, base, variant, c.base, c.variant)
		}
	}
}

// TestJoinModelReference protects the round trip the picker's rows and
// effort slider rely on: a default level adds no suffix to the wire value.
func TestJoinModelReference(t *testing.T) {
	t.Parallel()
	if got := clientcore.JoinModelReference("openai/gpt-test", ""); got != "openai/gpt-test" {
		t.Errorf("empty variant = %q, want the base model", got)
	}
	if got := clientcore.JoinModelReference("openai/gpt-test", "default"); got != "openai/gpt-test" {
		t.Errorf("default variant = %q, want the base model", got)
	}
	if got := clientcore.JoinModelReference("openai/gpt-test", "high"); got != "openai/gpt-test#high" {
		t.Errorf("variant = %q, want the suffixed reference", got)
	}
	base, variant := clientcore.SplitModelReference(clientcore.JoinModelReference("p/m", "max"))
	if base != "p/m" || variant != "max" {
		t.Errorf("round trip = %q, %q", base, variant)
	}
}
