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

// Invariant: metrics and span file flags stay off unless their own env vars are
// non-blank, and each value is forwarded as a separate argv element.
func TestDebugSpawnArgsForwardsMetricsAndSpansOnlyWhenSet(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		pprof   string
		metrics string
		spans   string
		want    []string
	}{
		{"all unset", "", "", "", nil},
		{"only metrics", "", "127.0.0.1:9090", "", []string{"--metrics-listen", "127.0.0.1:9090"}},
		{"only spans file", "", "", "/tmp/spans.jsonl", []string{"--telemetry-spans-file", "/tmp/spans.jsonl"}},
		{"all three with trimming", " 127.0.0.1:6060 ", " 127.0.0.1:0 ", " /tmp/a b.jsonl ", []string{
			"--pprof-listen", "127.0.0.1:6060", "--metrics-listen", "127.0.0.1:0", "--telemetry-spans-file", "/tmp/a b.jsonl",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := debugSpawnArgs(tc.pprof, tc.metrics, tc.spans); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("debugSpawnArgs(%q, %q, %q) = %q, want %q", tc.pprof, tc.metrics, tc.spans, got, tc.want)
			}
		})
	}
}
