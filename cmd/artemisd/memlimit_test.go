package main

import (
	"runtime/debug"
	"testing"
)

// Invariant: artemisd defaults to GOGC=50 and GOMEMLIMIT=192 MiB only when the
// standard Go environment variables are unset/empty, never overrides explicit
// operator values (including GOGC=off or a custom GOMEMLIMIT), and restore()
// puts every changed knob back to its exact prior value.
func TestApplyServerMemoryDefaultsRespectsEnvAndRestores(t *testing.T) {
	// Not parallel: debug.SetGCPercent and debug.SetMemoryLimit mutate
	// process-global runtime settings.
	t.Run("defaults applied and restored", func(t *testing.T) {
		beforeGC := currentGCPercent()
		beforeLimit := currentMemLimit()
		t.Cleanup(func() {
			debug.SetGCPercent(beforeGC)
			debug.SetMemoryLimit(beforeLimit)
		})

		restore := applyServerMemoryDefaults(func(string) string { return "" })
		if got := currentGCPercent(); got != defaultServerGOGC {
			t.Fatalf("default GC percent = %d, want %d", got, defaultServerGOGC)
		}
		if got := currentMemLimit(); got != defaultServerMemLimit {
			t.Fatalf("default memory limit = %d, want %d", got, defaultServerMemLimit)
		}

		restore()
		if got := currentGCPercent(); got != beforeGC {
			t.Errorf("restored GC percent = %d, want exact prior %d", got, beforeGC)
		}
		if got := currentMemLimit(); got != beforeLimit {
			t.Errorf("restored memory limit = %d, want exact prior %d", got, beforeLimit)
		}
	})

	t.Run("explicit GOGC and GOMEMLIMIT respected", func(t *testing.T) {
		beforeGC := currentGCPercent()
		beforeLimit := currentMemLimit()
		t.Cleanup(func() {
			debug.SetGCPercent(beforeGC)
			debug.SetMemoryLimit(beforeLimit)
		})

		debug.SetGCPercent(80)
		debug.SetMemoryLimit(384 << 20)
		env := map[string]string{
			serverGCPercentEnv: "80",
			serverMemLimitEnv:  "384MiB",
		}
		restore := applyServerMemoryDefaults(func(k string) string { return env[k] })
		defer restore()

		if got := currentGCPercent(); got != 80 {
			t.Errorf("explicit GOGC=80 overridden to %d", got)
		}
		if got := currentMemLimit(); got != 384<<20 {
			t.Errorf("explicit GOMEMLIMIT=384MiB overridden to %d", got)
		}
	})

	t.Run("explicit GOGC off respected", func(t *testing.T) {
		beforeGC := currentGCPercent()
		beforeLimit := currentMemLimit()
		t.Cleanup(func() {
			debug.SetGCPercent(beforeGC)
			debug.SetMemoryLimit(beforeLimit)
		})

		debug.SetGCPercent(-1)
		env := map[string]string{serverGCPercentEnv: "off"}
		restore := applyServerMemoryDefaults(func(k string) string { return env[k] })
		defer restore()

		if got := currentGCPercent(); got != -1 {
			t.Errorf("explicit GOGC=off overridden to %d", got)
		}
		// GOMEMLIMIT was unset in this subtest so it still gets the default.
		if got := currentMemLimit(); got != defaultServerMemLimit {
			t.Errorf("memory limit with only GOGC set = %d, want default %d", got, defaultServerMemLimit)
		}
	})
}
