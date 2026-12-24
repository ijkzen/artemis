package main

import (
	"reflect"
	"testing"
)

// Invariant: the desktop shell never turns on the managed Server's debug
// listener unless ARTEMIS_PPROF_LISTEN carries a non-blank address, and the
// address travels as a single argv value so extra flags cannot be smuggled.
func TestPProfSpawnArgsForwardsOnlyExplicitEnvValue(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"unset is off", "", nil},
		{"whitespace is off", " \t\n ", nil},
		{"fixed port forwarded", "127.0.0.1:6060", []string{"--pprof-listen", "127.0.0.1:6060"}},
		{"surrounding whitespace trimmed", " 127.0.0.1:0 ", []string{"--pprof-listen", "127.0.0.1:0"}},
		{"extra tokens stay inside single argv value", "127.0.0.1:6060 --listen 0.0.0.0", []string{"--pprof-listen", "127.0.0.1:6060 --listen 0.0.0.0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := pprofSpawnArgs(tc.raw)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("pprofSpawnArgs(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
