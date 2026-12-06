package state

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// TestScrubForkTextRewritesSourcePointers pins the boundary of the text scrub:
// only the shapes the server itself writes are rewritten. A subagent or shell
// block's id attribute becomes forkDetachedID, and so does the job ID a shell
// start-up notice states in prose; everything else — a block's body, another
// aggregate's ID, a file's contents that merely mention an ID, and a longer
// token that starts with a prefix — is kept byte for byte.
func TestScrubForkTextRewritesSourcePointers(t *testing.T) {
	t.Parallel()

	const (
		childID   = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
		jobID     = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
		messageID = "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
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
			name: "shell completion block",
			in:   `<shell id="` + jobID + `" state="exited" command="make">` + "\nok\n</shell>\n",
			want: `<shell id="` + forkDetachedID + `" state="exited" command="make">` + "\nok\n</shell>\n",
		},
		{
			name: "shell start prose",
			in: "Command moved to the background (job ID: " + jobID + ").\n" +
				"Output is streaming to: /state/tool-output/" + jobID + ".log\n" +
				"You will be notified when it completes. Do not poll.",
			want: "Command moved to the background (job ID: " + forkDetachedID + ").\n" +
				"Output is streaming to: /state/tool-output/" + forkDetachedID + ".log\n" +
				"You will be notified when it completes. Do not poll.",
		},
		{
			name: "not an id in a block",
			in:   `The model wrote <subagent id="ses_example" state="x"> in its answer.`,
			want: `The model wrote <subagent id="ses_example" state="x"> in its answer.`,
		},
		{
			name: "another aggregate's id in a block attribute",
			in:   `<shell id="` + messageID + `" state="x">y</shell>`,
			want: `<shell id="` + messageID + `" state="x">y</shell>`,
		},
		{
			name: "a file's contents that mention an id",
			in:   "func main() {\n\tlog.Println(\"" + childID + "\")\n}\n",
			want: "func main() {\n\tlog.Println(\"" + childID + "\")\n}\n",
		},
		{
			name: "a job id outside a start-up notice",
			in:   "the job " + jobID + " finished",
			want: "the job " + jobID + " finished",
		},
		{
			name: "a longer token that merely starts with a prefix",
			in:   "job ID: " + jobID + "abc is not an id.",
			want: "job ID: " + jobID + "abc is not an id.",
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

	// The IDs in the cases above are valid prefixed IDs; a typo in the fixture
	// would make the scrub cases pass vacuously.
	for _, id := range []string{childID, jobID, messageID} {
		if !protocol.ValidID(id) {
			t.Fatalf("fixture %q is not a valid prefixed ID", id)
		}
	}
}

// TestScrubForkTextIsIdempotent proves a rewritten pointer is left alone on a
// second pass, so a fork of a fork does not churn the marker.
func TestScrubForkTextIsIdempotent(t *testing.T) {
	t.Parallel()

	cases := []string{
		`<subagent id="ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc" state="completed" description="d">x</subagent>`,
		"Command moved to the background (job ID: job_0192f3a0-7b1c-7d2e-8f3a-123456789abc).\n" +
			"Output is streaming to: /state/tool-output/job_0192f3a0-7b1c-7d2e-8f3a-123456789abc.log\n",
	}
	for _, in := range cases {
		once := scrubForkText(in)
		if !strings.Contains(once, forkDetachedID) {
			t.Fatalf("first pass = %q, want the detached marker", once)
		}
		if twice := scrubForkText(once); twice != once {
			t.Errorf("second pass = %q, want %q", twice, once)
		}
	}
}
