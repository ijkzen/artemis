package telemetry_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// Invariant: provider envelope/budget metric helpers are nil-safe with zero
// allocations when telemetry is off, and every emitted label value passes the
// hard-coded value allowlist (unknown values collapse to "other").
func TestEnvelopeMetricHelpersNilSafetyAndLabelAllowlists(t *testing.T) {
	var nilRec *telemetry.Recorder
	allocs := testing.AllocsPerRun(100, func() {
		nilRec.ObserveProviderAdmissionWait("granted", time.Millisecond)
		nilRec.AddProviderAdmissionAttempt("primary", "succeeded")
		nilRec.AddBudgetExceeded("tokens")
	})
	if allocs != 0 {
		t.Fatalf("nil recorder envelope metric helpers allocated %v, want 0", allocs)
	}

	rec := telemetry.New(telemetry.Options{EnableMetrics: true, SpanHandler: func(telemetry.SpanRecord) {}})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	rec.ObserveProviderAdmissionWait("granted", 20*time.Millisecond)
	rec.ObserveProviderAdmissionWait("provider_x-secret-canary", 5*time.Millisecond)
	rec.AddProviderAdmissionAttempt("primary", "succeeded")
	rec.AddProviderAdmissionAttempt("title", "throttled")
	rec.AddProviderAdmissionAttempt("ses_secret_model", "other_outcome")
	rec.AddBudgetExceeded("tokens")
	rec.AddBudgetExceeded("secret_budget_name")

	out := rec.SnapshotMetrics()
	for _, want := range []string{
		`artemis_provider_admission_queue_wait_duration_seconds_count{outcome="granted"} 1`,
		`artemis_provider_admission_queue_wait_duration_seconds_count{outcome="other"} 1`,
		`artemis_provider_admission_attempts_total{request_kind="primary",outcome="succeeded"} 1`,
		`artemis_provider_admission_attempts_total{request_kind="title",outcome="throttled"} 1`,
		`artemis_provider_admission_attempts_total{request_kind="other",outcome="other"} 1`,
		`artemis_agent_budget_exceeded_total{budget="tokens"} 1`,
		`artemis_agent_budget_exceeded_total{budget="other"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output missing %q\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"provider_x-secret-canary", "ses_secret_model", "other_outcome", "secret_budget_name"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("high-cardinality or unlisted label leaked into metrics: %q", forbidden)
		}
	}
}

// Invariant: budget_exceeded is in the bounded error_code enum normalizer so
// budget terminal spans are labeled explicitly (not collapsed to "other").
func TestBudgetExceededInErrorCodeAllowlist(t *testing.T) {
	t.Parallel()
	rec := telemetry.New(telemetry.Options{EnableMetrics: true, SpanHandler: func(telemetry.SpanRecord) {}})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	_, span := rec.StartSpan(context.Background(), "model.attempt",
		telemetry.Str("artemis.model_role", "primary"),
		telemetry.Str("artemis.error_code", "budget_exceeded"))
	span.End("failed")

	out := rec.SnapshotMetrics()
	if !strings.Contains(out, `error_code="budget_exceeded"`) {
		t.Fatalf("artemis.model.attempt.duration missing explicit error_code=\"budget_exceeded\" label:\n%s", out)
	}
}
