package agent

import "testing"

func TestDefaultMaxRetriesIsTen(t *testing.T) {
	t.Parallel()
	o := Options{}.withDefaults()
	if DefaultMaxRetries != 10 || o.MaxRetries != 10 {
		t.Fatalf("DefaultMaxRetries=%d withDefaults=%d, want 10 (10 retries / 11 attempts)", DefaultMaxRetries, o.MaxRetries)
	}
	// Explicit negative disables retries without being replaced by default.
	off := Options{MaxRetries: -1}.withDefaults()
	if off.MaxRetries != 0 {
		t.Fatalf("MaxRetries -1 withDefaults = %d, want 0", off.MaxRetries)
	}
}
