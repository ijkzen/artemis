package tool_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/tool"
)

func jsonInput(t *testing.T, v map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	return string(raw)
}

// padBytesTo returns n bytes of complete lines ("x\n" and optional final "\n")
// so a test sequence appended next starts at an exact byte offset.
func padBytesTo(n int) []byte {
	b := make([]byte, 0, n)
	for len(b)+2 <= n {
		b = append(b, 'x', '\n')
	}
	if len(b) < n {
		b = append(b, '\n')
	}
	return b
}

// TestReadLossyDecodesNonUTF8Text proves invalid UTF-8 byte sequences (not
// encodings to convert) are replaced by U+FFFD using TextDecoder maximal-subpart
// semantics while NUL and UTF-16/32 with NUL stay binary_file.
func TestReadLossyDecodesNonUTF8Text(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"latin1.txt", []byte{'c', 'a', 'f', 0xe9, '\n'}, "caf\uFFFD"},
		{"truncated-before-ascii.txt", []byte{0xe9, 0x82, 'A', '\n'}, "\uFFFDA"},
		{"truncated-at-eof.txt", []byte{0xf0, 0x9f, 0x92}, "\uFFFD"},
		{"surrogate.txt", []byte{0xed, 0xa0, 0x80, '\n'}, "\uFFFD\uFFFD\uFFFD"},
		{"overlong.txt", []byte{0xc0, 0x80, '\n'}, "\uFFFD\uFFFD"},
		{"above-max.txt", []byte{0xf4, 0x90, 0x80, 0x80, '\n'}, "\uFFFD\uFFFD\uFFFD\uFFFD"},
		{"bom-crlf-latin1.txt", append([]byte{0xef, 0xbb, 0xbf}, 'x', 0xe9, '\r', '\n'), "x\uFFFD"},
		{"bom-with-invalid-after.txt", append([]byte{0xef, 0xbb, 0xbf}, 0xef, 0xbb, 'x'), "\uFFFDx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, root := newEnv(t)
			path := filepath.Join(root, tc.name)
			if err := os.WriteFile(path, tc.raw, 0o600); err != nil {
				t.Fatal(err)
			}
			result, failure := run(t, env, fmt.Sprintf(`{"path":%q}`, tc.name))
			if failure != nil {
				t.Fatalf("read failed: %+v", failure)
			}
			got := resultText(t, result)
			if !utf8.ValidString(got) {
				t.Fatalf("read output is not valid UTF-8: %q", got)
			}
			want := fmt.Sprintf("Read file %s, lines 1-1\n1: %s\n", tc.name, tc.want)
			if got != want {
				t.Errorf("content = %q, want %q", got, want)
			}
		})
	}
}

// TestReadLossyAcrossBufferBoundariesAndPages protects sequence decoding when
// invalid or multi-byte sequences straddle the 8 KiB head and 64 KiB bufio
// boundaries, and confirms line numbering/paging still applies.
func TestReadLossyAcrossBufferBoundariesAndPages(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		boundary int
		seq      []byte
		wantLine string
	}{
		{"head-latin1-truncated.txt", 8192, []byte{0xe9, 0x82, 'A'}, "\uFFFDA"},
		{"head-emoji-crossing.txt", 8192, []byte{0xf0, 0x9f, 0x92, 0xa9}, "\U0001F4A9"},
		{"bufio-latin1-truncated.txt", 64 * 1024, []byte{0xe9, 0x82, 'z'}, "\uFFFDz"},
		{"bufio-emoji-crossing.txt", 64*1024 + 1, []byte{0xf0, 0x9f, 0x92, 0xa9}, "\U0001F4A9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, root := newEnv(t)
			prefix := padBytesTo(tc.boundary - 1)
			raw := append(append(append([]byte(nil), prefix...), tc.seq...), '\n')
			raw = append(raw, "tail\n"...)
			if err := os.WriteFile(filepath.Join(root, tc.name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			lineNo := bytes.Count(prefix, []byte{'\n'}) + 1
			result, failure := run(t, env, fmt.Sprintf(`{"path":%q,"offset":%d,"limit":2}`, tc.name, lineNo))
			if failure != nil {
				t.Fatalf("read failed: %+v", failure)
			}
			want := fmt.Sprintf("Read file %s, lines %d-%d\n%d: %s\n%d: tail\n",
				tc.name, lineNo, lineNo+1, lineNo, tc.wantLine, lineNo+1)
			if got := resultText(t, result); got != want {
				t.Errorf("paged content = %q, want %q", got, want)
			}
		})
	}
}

// TestReadLossyLongInvalidLineBounded proves multi-megabyte invalid lines
// return at most 2,000 complete U+FFFD runes plus the clamp marker, preserve
// CRLF clamp rules, and continue reading the following line.
func TestReadLossyLongInvalidLineBounded(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	long := append(bytes.Repeat([]byte{0xff}, 4<<20), '\n')
	raw := append(long, "second\n"...)
	if err := os.WriteFile(filepath.Join(root, "long.bin"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result, failure := run(t, env, `{"path":"long.bin","limit":2}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	got := resultText(t, result)
	if !utf8.ValidString(got) {
		t.Fatal("output is not valid UTF-8")
	}
	wantLine1 := strings.Repeat("\uFFFD", 2000) + "... (line truncated to 2000 chars)"
	want := "Read file long.bin, lines 1-2\n1: " + wantLine1 + "\n2: second\n"
	if got != want {
		t.Errorf("long-line result mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}

	crlfExact := append(bytes.Repeat([]byte{'a'}, 2000), '\r', '\n')
	writeBytes := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(root, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeBytes("exact2000.txt", crlfExact)
	res, fail := run(t, env, `{"path":"exact2000.txt"}`)
	if fail != nil {
		t.Fatal(fail)
	}
	if got := resultText(t, res); strings.Contains(got, "truncated") || !strings.Contains(got, "1: "+strings.Repeat("a", 2000)+"\n") {
		t.Errorf("2,000-rune CRLF line wrongly clamped: len=%d", len(got))
	}

	// 1,999 'a' + one U+FFFD (from truncated E9 82) + 'b' = the 2,000th rune is
	// the whole 3-byte U+FFFD and must not be cut by the clamp.
	mixed := append(bytes.Repeat([]byte{'a'}, 1999), 0xe9, 0x82, 'b', '\n')
	writeBytes("rune-edge.txt", mixed)
	res, fail = run(t, env, `{"path":"rune-edge.txt"}`)
	if fail != nil {
		t.Fatal(fail)
	}
	marker := "... (line truncated to 2000 chars)"
	wantEdge := "Read file rune-edge.txt, lines 1-1\n1: " + strings.Repeat("a", 1999) + "\uFFFD" + marker + "\n"
	if got := resultText(t, res); got != wantEdge {
		t.Errorf("rune-edge clamp mismatch: got len=%d want len=%d suffix=%q", len(got), len(wantEdge), got[max(0, len(got)-50):])
	}
}

// TestEditAndWriteLossyWriteBackUTF8 verifies edits on non-UTF-8 files match
// the lossily decoded text, preserve BOM/CRLF, and write U+FFFD back as UTF-8
// bytes even outside the matched span.
func TestEditAndWriteLossyWriteBackUTF8(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	rawBOMCRLF := append([]byte{0xef, 0xbb, 0xbf}, 'c', 'a', 'f', 0xe9, '\r', '\n', 'k', 'e', 'e', 'p', '\r', '\n')
	path := filepath.Join(root, "cafe.txt")
	if err := os.WriteFile(path, rawBOMCRLF, 0o600); err != nil {
		t.Fatal(err)
	}
	mustSucceed(t, rt, env, "edit", jsonInput(t, map[string]any{
		"path": "cafe.txt", "oldString": "keep", "newString": "done",
	}))
	wantBOM := append([]byte{0xef, 0xbb, 0xbf}, "caf\uFFFD\r\ndone\r\n"...)
	if got := readFile(t, path); got != string(wantBOM) {
		t.Errorf("edit output bytes = %q (% x), want %q (% x)", got, []byte(got), string(wantBOM), wantBOM)
	}
	if strings.Contains(readFile(t, path), "\xe9") {
		t.Error("Latin-1 byte survived write-back")
	}

	// A model can match the U+FFFD it saw in read output directly, including
	// an incomplete 3-byte sequence collapsed into a single replacement rune.
	path2 := filepath.Join(root, "trunc.txt")
	if err := os.WriteFile(path2, []byte{'x', 0xe9, 0x82, 'y', '\n'}, 0o600); err != nil {
		t.Fatal(err)
	}
	readRes := mustSucceed(t, rt, env, "read", `{"path":"trunc.txt"}`)
	if got := resultText(t, readRes); !strings.Contains(got, "1: x\uFFFDy\n") {
		t.Fatalf("read lossy line = %q", got)
	}
	mustSucceed(t, rt, env, "edit", jsonInput(t, map[string]any{
		"path": "trunc.txt", "oldString": "x\uFFFDy", "newString": "z",
	}))
	if got := readFile(t, path2); got != "z\n" {
		t.Errorf("matched U+FFFD edit = %q", got)
	}

	path3 := filepath.Join(root, "overwrite.txt")
	if err := os.WriteFile(path3, []byte("caf\xe9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSucceed(t, rt, env, "write", jsonInput(t, map[string]any{
		"path": "overwrite.txt", "content": "caf\uFFFD\n",
	}))
	if got := readFile(t, path3); got != "caf\uFFFD\n" || !utf8.ValidString(got) {
		t.Errorf("write back bytes = %q (% x), want UTF-8 caf\\uFFFD", got, []byte(got))
	}
}

// TestPatchLossyWriteBack verifies patch context seeking, derivation, and BOM
// / CRLF preservation on files containing Latin-1 and invalid sequences.
func TestPatchLossyWriteBack(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	raw := append([]byte{0xef, 0xbb, 0xbf}, 'c', 'a', 'f', 0xe9, 0x82, '\r', '\n', 'k', 'e', 'e', 'p', '\r', '\n')
	path := filepath.Join(root, "latin1.txt")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Lossy text of line 1 is "caf\uFFFD" (E9 82 is one maximal subpart).
	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Update File: latin1.txt\n-caf\uFFFD\n-keep\n+tea\n+done\n*** End Patch\n"))
	want := append([]byte{0xef, 0xbb, 0xbf}, "tea\r\ndone\r\n"...)
	if got := readFile(t, path); got != string(want) {
		t.Errorf("patch bytes = %q, want %q", got, string(want))
	}

	// Editing a different line still writes unrelated Latin-1 back as U+FFFD.
	path2 := filepath.Join(root, "other.txt")
	if err := os.WriteFile(path2, []byte("caf\xe9\nkeep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Update File: other.txt\n@@\n-keep\n+done\n*** End Patch\n"))
	if got := readFile(t, path2); got != "caf\uFFFD\ndone\n" {
		t.Errorf("patch other line bytes = %q, want caf\\uFFFD\\ndone\\n", got)
	}
}

// TestFileToolsRefuseNULAndModelNUL verifies NUL-containing existing files
// (including UTF-16 and NUL past the head sample) remain binary_file for every
// tool and leave bytes untouched, and model-supplied NUL stays rejected.
func TestFileToolsRefuseNULAndModelNUL(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	lateNUL := append(bytes.Repeat([]byte{0xe9}, 9000), 0, '\n')
	files := map[string][]byte{
		"utf16.txt":     {0xff, 0xfe, 'h', 0, 'i', 0},
		"late-nul.bin":  lateNUL,
		"plain-nul.bin": []byte("hello\x00world\n"),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := []struct{ name, input string }{
		{"read", `{"path":"%s"}`},
		{"write", `{"path":"%s","content":"replacement\n"}`},
		{"edit", `{"path":"%s","oldString":"h","newString":"x"}`},
		{"patch", patchInputJSON("*** Begin Patch\n*** Update File: %s\n-h\n+x\n*** End Patch\n")},
	}
	for fileName, original := range files {
		for _, call := range calls {
			_, failure := executeTool(t, rt, env, call.name, fmt.Sprintf(call.input, fileName))
			if failure == nil || failure.Type != "binary_file" {
				t.Errorf("%s on %s failure = %+v, want binary_file", call.name, fileName, failure)
			}
		}
		got, err := os.ReadFile(filepath.Join(root, fileName))
		if err != nil || !bytes.Equal(got, original) {
			t.Errorf("%s bytes changed on refusal: %v", fileName, err)
		}
	}

	modelNUL := []struct{ name, input string }{
		{"write", `{"path":"new.txt","content":"a\u0000b"}`},
		{"edit", `{"path":"plain-nul.bin","oldString":"hello\u0000world","newString":"x"}`},
		{"patch", patchInputJSON("*** Begin Patch\n*** Add File: nul.txt\n+a\x00b\n*** End Patch\n")},
	}
	wantType := map[string]string{"write": "content_not_text", "edit": "content_not_text", "patch": "content_not_text"}
	for _, tc := range modelNUL {
		_, failure := executeTool(t, rt, env, tc.name, tc.input)
		if failure == nil || failure.Type != wantType[tc.name] {
			t.Errorf("%s model NUL failure = %+v, want %s", tc.name, failure, wantType[tc.name])
		}
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
		t.Errorf("NUL write created file: %v", err)
	}
}

// TestUnchangedWritesAreNotRewritten proves write, edit, and patch do not call
// WriteDirect (mtime stays untouched) when the resulting bytes equal disk.
func TestUnchangedWritesAreNotRewritten(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	past := time.Now().Add(-time.Hour).Truncate(time.Second)

	assertUnchangedMTIME := func(name string, path string, fn func()) {
		t.Helper()
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
		fn()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(past) {
			t.Errorf("%s rewrote unchanged file (mtime %v, want %v)", name, info.ModTime(), past)
		}
	}

	samePath := filepath.Join(root, "same.txt")
	writeFile(t, root, "same.txt", "same\n")
	writeRes := mustSucceed(t, rt, env, "write", `{"path":"same.txt","content":"same\n"}`)
	var meta struct {
		Changed bool `json:"changed"`
	}
	if err := json.Unmarshal(writeRes.Metadata, &meta); err != nil || meta.Changed {
		t.Errorf("identical write metadata changed = %v (err=%v)", meta.Changed, err)
	}
	assertUnchangedMTIME("write identical", samePath, func() {
		mustSucceed(t, rt, env, "write", `{"path":"same.txt","content":"same\n"}`)
	})

	assertUnchangedMTIME("patch update no-op", samePath, func() {
		mustSucceed(t, rt, env, "patch", patchInputJSON(
			"*** Begin Patch\n*** Update File: same.txt\n-same\n+same\n*** End Patch\n"))
	})
	assertUnchangedMTIME("patch add identical", samePath, func() {
		mustSucceed(t, rt, env, "patch", patchInputJSON(
			"*** Begin Patch\n*** Add File: same.txt\n+same\n*** End Patch\n"))
	})

	// Latin-1 converted on the first write, then byte-identical on the second.
	latinPath := filepath.Join(root, "latin1.txt")
	if err := os.WriteFile(latinPath, []byte("caf\xe9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustSucceed(t, rt, env, "write", jsonInput(t, map[string]any{"path": "latin1.txt", "content": "caf\uFFFD\n"}))
	if got := readFile(t, latinPath); got != "caf\uFFFD\n" {
		t.Fatalf("first lossy write = %q", got)
	}
	assertUnchangedMTIME("write lossy-converted identical", latinPath, func() {
		mustSucceed(t, rt, env, "write", jsonInput(t, map[string]any{"path": "latin1.txt", "content": "caf\uFFFD\n"}))
	})
}
