package daemon

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSplitCommandPrompt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		text      string
		id        string
		arguments string
		ok        bool
	}{
		{text: "/fix", id: "fix", arguments: "", ok: true},
		{text: "/fix one two", id: "fix", arguments: "one two", ok: true},
		{text: "/ops/deploy eu-west-1", id: "ops/deploy", arguments: "eu-west-1", ok: true},
		{text: "/fix\nnext line", id: "fix", arguments: "next line", ok: true},
		{text: "plain prompt"},
		{text: "/"},
		{text: ""},
		{text: "/ spaced"},
	}
	for _, c := range cases {
		id, arguments, ok := splitCommandPrompt(c.text)
		if ok != c.ok || id != c.id || arguments != c.arguments {
			t.Errorf("splitCommandPrompt(%q) = (%q, %q, %v), want (%q, %q, %v)",
				c.text, id, arguments, ok, c.id, c.arguments, c.ok)
		}
	}
}

func TestCommandShellRunReturnsOutputAndExitNotice(t *testing.T) {
	t.Parallel()

	runner := &commandShell{dir: t.TempDir()}
	output, err := runner.Run(context.Background(), `printf 'hello'`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if output != "hello" {
		t.Errorf("output = %q, want hello", output)
	}

	output, err = runner.Run(context.Background(), `printf 'bad'; exit 3`)
	if err != nil {
		t.Fatalf("Run nonzero: %v", err)
	}
	if !strings.Contains(output, "bad") || !strings.Contains(output, "Exited with code 3") {
		t.Errorf("output = %q, want the output and the exit notice", output)
	}
}

func TestCommandShellRunStopsWhenCancelled(t *testing.T) {
	t.Parallel()

	runner := &commandShell{dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	if _, err := runner.Run(ctx, "sleep 5"); err == nil {
		t.Fatal("Run succeeded, want a cancelled block to fail")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("Run took %v, want the cancellation to end it promptly", elapsed)
	}
}
