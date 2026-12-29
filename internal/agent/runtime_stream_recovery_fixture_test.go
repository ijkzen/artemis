package agent_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// Stream-recovery benchmark scenarios are verified to reach their exact durable
// injection state and meet their policy/ledger invariants under -race in
// make check (recoverable 100% with 0 re-runs; partial/mutation policies obeyed).
func TestStreamRecoveryBenchmarkScenariosMeetPolicies(t *testing.T) {
	t.Parallel()

	scenarios := []string{"read-committed-success", "partial-sibling-abort", "mutation-write-committed"}
	for _, scenario := range scenarios {
		for _, telemetryOn := range []bool{false, true} {
			scenario, telemetryOn := scenario, telemetryOn
			name := scenario + "/off"
			if telemetryOn {
				name = scenario + "/on"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					t.Cleanup(func() { _ = rec.Shutdown(context.Background()) })
				}
				op := prepareRecoveryRun(t, scenario, rec)
				t.Cleanup(op.cleanup)
				op.measure(t)
				st := op.stats(t)
				if !st.policyOK {
					t.Fatalf("scenario %s (telemetry=%v) failed policy: %+v", scenario, telemetryOn, st)
				}
				if st.recoverToTerminalMS <= 0 || st.recoverToTerminalMS > 10000 {
					t.Fatalf("recoverToTerminalMS = %f, want >0 and bounded", st.recoverToTerminalMS)
				}
			})
		}
	}
}
