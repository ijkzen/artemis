package tool_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

// Invariant: when exact/typography/line passes miss and every oldString line
// carries read's "<n>: " or "<n>\t" prefix, edit strips the prefix and matches
// exact text (P1-4, ZCode line_number_prefix_stripped).
func TestEditAutoStripsReadLineNumberPrefixesByDefault(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "zero\nalpha\nbeta\ngamma\n")

	mustSucceed(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"2: alpha\n3: beta","newString":"ALPHA2\nBETA2"}`)
	if got := readFile(t, path); got != "zero\nALPHA2\nBETA2\ngamma\n" {
		t.Errorf("prefix-stripped edit file = %q", got)
	}

	// Tab-separated prefix form also accepted.
	mustSucceed(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"4\tgamma","newString":"GAMMA4"}`)
	if got := readFile(t, path); got != "zero\nALPHA2\nBETA2\nGAMMA4\n" {
		t.Errorf("tab prefix edit file = %q", got)
	}

	// Mixed line (one prefixed, one plain) must NOT strip partial prefixes.
	_, failure := executeTool(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"1: zero\nALPHA2","newString":"nope"}`)
	if failure == nil || failure.Type != "old_string_not_found" {
		t.Fatalf("partially prefixed oldString failure = %+v, want old_string_not_found", failure)
	}

	// Prefix-stripped match still honors uniqueness when replaceAll is false.
	writeFile(t, root, "dup.txt", "same\nsame\n")
	_, failure = executeTool(t, runtime, env, "edit",
		`{"path":"dup.txt","oldString":"1: same","newString":"other"}`)
	if failure == nil || failure.Type != "old_string_not_unique" {
		t.Errorf("non-unique prefix-stripped match failure = %+v, want old_string_not_unique", failure)
	}
}

// Invariant: stale oldString that misses everywhere returns
// old_string_not_found (ADR-0006 unchanged) with a real nearby line number and
// snippet hint, without modifying the file (P1-4).
func TestEditOldStringNotFoundIncludesNearestLineHint(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	content := "line 1\nline 2\nfunc computeValue(x int) int {\n    return x + 10\n}\nline 6\nline 7\nline 8\n"
	path := writeFile(t, root, "calc.go", content)

	_, failure := executeTool(t, runtime, env, "edit",
		`{"path":"calc.go","oldString":"func computeValu(x int) int {\n    return x + 99\n}","newString":"func computeValu(x int) int {\n    return x + 1\n}"}`)
	if failure == nil {
		t.Fatal("stale oldString unexpectedly matched")
	}
	if failure.Type != "old_string_not_found" {
		t.Fatalf("failure type = %q, want old_string_not_found (ADR-0006)", failure.Type)
	}
	if !strings.Contains(failure.Message, "3") {
		t.Errorf("not-found message lacks candidate line number 3: %q", failure.Message)
	}
	if !strings.Contains(failure.Message, "return x + 10") {
		t.Errorf("not-found message lacks nearby real file content snippet: %q", failure.Message)
	}
	if got := readFile(t, path); got != content {
		t.Errorf("not-found edit modified file: %q", got)
	}
}

// Invariant: edit success text keeps "Edited <path> (N replacement[s])" on
// line 1 and appends a small numbered context window of the changed lines (P1-4).
func TestEditSuccessReturnsChangedLineContextWindow(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	content := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\n"
	path := writeFile(t, root, "ctx.txt", content)

	res := mustSucceed(t, runtime, env, "edit",
		`{"path":"ctx.txt","oldString":"l4\nl5","newString":"L4-NEW\nL5-NEW"}`)
	text := resultText(t, res)
	firstLine := strings.SplitN(text, "\n", 2)[0]
	if firstLine != "Edited ctx.txt (1 replacement)" {
		t.Errorf("first line = %q, want Edited ctx.txt (1 replacement)", firstLine)
	}
	// ±2 lines around changed lines 4-5 -> lines 2..7 shown, with real new content.
	if !strings.Contains(text, "2: l2") || !strings.Contains(text, "7: l7") {
		t.Errorf("success text lacks ±2 context line numbers 2 and 7: %q", text)
	}
	if !strings.Contains(text, "4: L4-NEW") || !strings.Contains(text, "5: L5-NEW") {
		t.Errorf("success text lacks updated lines 4-5 content: %q", text)
	}
	if strings.Contains(text, "8: l8") || strings.Contains(text, "1: l1") {
		t.Errorf("context window not bounded around edit (leaked unrelated lines): %q", text)
	}
	if got := readFile(t, path); got != "l1\nl2\nl3\nL4-NEW\nL5-NEW\nl6\nl7\nl8\n" {
		t.Errorf("edited file content wrong: %q", got)
	}
}

// Invariant: broad line_trimmed matcher (ignoring leading indentation) is OFF
// by default so indentation mistakes still report old_string_not_found (P1-4).
func TestEditWideLineTrimmedMatcherIsOptInOnly(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	writeFile(t, root, "indent.go", "package a\nfunc f() {\n\t\tx := 1\n\t\t_ = x\n}\n")

	_, failure := executeTool(t, runtime, env, "edit",
		`{"path":"indent.go","oldString":"x := 1\n_ = x","newString":"x := 2\n_ = x"}`)
	if failure == nil || failure.Type != "old_string_not_found" {
		t.Fatalf("indentation-mismatch edit with default options = %+v, want old_string_not_found", failure)
	}
}

// Invariant: opt-in EditLineTrimmed matches unique lines ignoring indentation,
// and still refuses ambiguous or replaceAll broad edits (P1-4 safety bounds).
func TestEditLineTrimmedOptInUniqueOnly(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, EditLineTrimmed: true})
	path := writeFile(t, root, "indent.go", "package a\nfunc f() {\n\t\tx := 1\n\t\t_ = x\n}\n")

	mustSucceed(t, runtime, env, "edit",
		`{"path":"indent.go","oldString":"x := 1","newString":"x := 2"}`)
	if got := readFile(t, path); !strings.Contains(got, "\t\tx := 2") {
		t.Errorf("line_trimmed edit did not preserve indentation or apply: %q", got)
	}

	// Ambiguous across file -> never applies broad match.
	writeFile(t, root, "amb.txt", "  a\n    a\n")
	_, failure := executeTool(t, runtime, env, "edit",
		`{"path":"amb.txt","oldString":"a","newString":"b"}`)
	if failure == nil {
		t.Error("ambiguous broad line_trimmed edit unexpectedly succeeded")
	}

	// replaceAll -> broad matcher skipped even when opt-in.
	writeFile(t, root, "ra.txt", "  q\n    q\n")
	mustSucceed(t, runtime, env, "edit",
		`{"path":"ra.txt","oldString":"q","newString":"z","replaceAll":true}`)
	if got := readFile(t, filepath.Join(root, "ra.txt")); got != "  z\n    z\n" {
		t.Errorf("replaceAll must use exact/line passes, got %q", got)
	}
}
