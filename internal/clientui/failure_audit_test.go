package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// The session failure banner's details dialog (failureDetails in
// clientui/failure.go) is a clientui.Modal caller too: its long raw message,
// code and execution ID must stay inside the dialog card and pass the
// rendered-frame audit on both desktop and touch densities.
func TestFailureDetailsDialogAuditsClean(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		w, h      int
		density   clientui.Density
		minHit    float32
		textScale float32
	}{
		{name: "desktop", w: 1280, h: 820, density: clientui.DensityCompact, minHit: 24, textScale: 1},
		{name: "desktop narrow", w: 600, h: 700, density: clientui.DensityCompact, minHit: 24, textScale: 1},
		{name: "touch 200% text", w: 390, h: 844, density: clientui.DensityComfortable, minHit: 44, textScale: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			open := true
			tt := ui.NewTesterWith(func(c *ui.Context) {
				ui.Column(c).Fill().Padding(16).Children(func() {
					clientui.FailureBanner(c, clientui.FailureOptions{
						Code:        "provider_authentication_failed",
						Message:     "The upstream provider rejected the stored credential while negotiating a response stream. Re-enter the API key in Providers & Models and retry.",
						ExecutionID: "exec_0192f3a0-7b1c-7d2e-8f3a-123456789abcdef0",
						Density:     tc.density,
						DetailsOpen: &open,
					})
				})
			}, tc.w, tc.h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, TextScale: tc.textScale}})
			tt.Frame()
			audit.Run(t, tt, audit.Options{
				Fixture: "failure-details " + tc.name, WindowW: tc.w, WindowH: tc.h,
				MinHitSide: tc.minHit,
			})
		})
	}
}
