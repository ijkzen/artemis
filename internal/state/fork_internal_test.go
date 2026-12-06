package state

import (
	"strings"
	"testing"
)

// TestScrubForkTextRewritesOnlyServerBlockIDs pins the boundary of the text
// scrub: a server-generated subagent or shell opening tag loses a pointing id
// attribute, while the rest of the block, a non-ID attribute, and user prose
// that merely resembles a block are untouched.
func TestScrubForkTextRewritesOnlyServerBlockIDs(t *testing.T) {
	t.Parallel()

	const (
		childID = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
		jobID   = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "subagent block",
			in:   `<subagent id="` + childID + `" state="completed" description="find call sites">` + "\nFound three call sites.\n</subagent>\n",
			want: `<subagent id="` + forkDetachedID + `" state="completed" description="find call sites">` + "\nFound three call sites.\n</subagent>\n",
		},
		{
			name: "shell block",
			in:   `<shell id="` + jobID + `" state="running" command="echo hi">` + "\nCommand moved to the background.\n</shell>\n",
			want: `<shell id="` + forkDetachedID + `" state="running" command="echo hi">` + "\nCommand moved to the background.\n</shell>\n",
		},
		{
			name: "prose that resembles a block",
			in:   `The model wrote <subagent id="ses_example" state="x"> in its answer.`,
			want: `The model wrote <subagent id="ses_example" state="x"> in its answer.`,
		},
		{
			name: "an unrelated prefixed id outside a block",
			in:   `See ` + childID + ` for details.`,
			want: `See ` + childID + ` for details.`,
		},
		{
			name: "assignment that is not a server block",
			in:   `<div id="` + childID + `">x</div>`,
			want: `<div id="` + childID + `">x</div>`,
		},
		{
			name: "no text",
			in:   "",
			want: "",
		},
	}
	for _, tc := range cases {
		if got := scrubForkText(tc.in); got != tc.want {
			t.Errorf("%s: scrubForkText(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestScrubForkTextIsIdempotent proves a rewritten block is left alone on a
// second pass, so a fork of a fork does not churn the marker.
func TestScrubForkTextIsIdempotent(t *testing.T) {
	t.Parallel()

	const in = `<subagent id="ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc" state="completed" description="d">x</subagent>`
	once := scrubForkText(in)
	if !strings.Contains(once, `id="`+forkDetachedID+`"`) {
		t.Fatalf("first pass = %q, want the detached marker", once)
	}
	if twice := scrubForkText(once); twice != once {
		t.Errorf("second pass = %q, want %q", twice, once)
	}
}
