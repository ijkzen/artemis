package childenv_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/childenv"
)

// Invariant: non-interactive tool/job children get non-paging, non-progress-bar,
// unbuffered Python defaults while interactive PTYs keep their TERM/color (P1-3).
func TestBuildNonInteractiveToolEnvDefaults(t *testing.T) {
	t.Parallel()

	env := childenv.Build([]string{"PATH=/usr/bin"}, childenv.Options{Terminal: false})
	for k, want := range map[string]string{
		"TERM": "dumb", "PAGER": "cat", "GIT_PAGER": "cat", "MANPAGER": "cat",
		"LESS": "-R", "PIP_PROGRESS_BAR": "off", "TQDM_DISABLE": "1", "PYTHONUNBUFFERED": "1",
	} {
		if got, ok := childenv.Lookup(env, k); !ok || got != want {
			t.Errorf("%s = %q (%v), want %q", k, got, ok, want)
		}
	}

	pty := childenv.Build([]string{"PATH=/usr/bin"}, childenv.Options{Terminal: true})
	for _, k := range []string{"LESS", "PIP_PROGRESS_BAR", "TQDM_DISABLE", "PYTHONUNBUFFERED"} {
		if got, ok := childenv.Lookup(pty, k); ok {
			t.Errorf("interactive PTY forced %s=%q; want inherited/unset", k, got)
		}
	}
}
