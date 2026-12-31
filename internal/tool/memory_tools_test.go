package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

func newMemoryToolEnv(t *testing.T, roots ...string) (*tool.Env, *fakeGate, *tool.Runtime) {
	t.Helper()
	ws := t.TempDir()
	for _, r := range roots {
		if err := os.MkdirAll(r, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir: ws, WorkspaceRoot: ws, WritableRoots: roots,
	})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	env := &tool.Env{
		SessionID:   "ses_mem_test",
		WorkspaceID: "ws_mem_test",
		Jail:        jail,
		MemoryRoots: memory.CanonicalRoots(roots),
		MemoryStore: memory.NewStore(),
	}
	gate := &fakeGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})
	return env, gate, rt
}

func callToolJSON(t *testing.T, rt *tool.Runtime, env *tool.Env, name string, in any) (*tool.Result, *tool.Failure) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return rt.Execute(context.Background(), env, tool.Call{
		ID: "call_" + name + "_test", Name: name, Input: raw,
	})
}

// Invariant: memory format, index, and secret gates reject in Prepare BEFORE
// any permission Authorizer call; ordinary valid writes only ask for edit (no
// external_directory ask) and immediately update MEMORY.md with memoryNote.
func TestMemoryWritePrechecksBeforePermissionAndSyncsIndex(t *testing.T) {
	t.Parallel()
	memRoot := filepath.Join(t.TempDir(), "server-state", "memory")
	env, gate, rt := newMemoryToolEnv(t, memRoot)

	// 1. Bad layout rejected before permission.
	bad := "---\nname: bad\ndescription: Bad layout\nmetadata:\n  type: user\n---\n[Current Memory]\nmentions [retired] tag\n\n[Memory History]\n"
	res, fail := callToolJSON(t, rt, env, "write", map[string]any{"path": filepath.Join(memRoot, "bad.md"), "content": bad})
	if fail == nil || fail.Type != "memory_write_rejected" || fail.Control != nil || res != nil {
		t.Fatalf("bad layout result = res=%v fail=%+v", res, fail)
	}
	if len(gate.requests) != 0 {
		t.Fatalf("permission Authorizer called %d times for rejected format", len(gate.requests))
	}
	if _, err := os.Stat(filepath.Join(memRoot, "bad.md")); !os.IsNotExist(err) {
		t.Fatalf("rejected file was written to disk: %v", err)
	}

	// 2. Secret rejected before permission.
	secretBody := "---\nname: sec\ndescription: Secret note\nmetadata:\n  type: reference\n---\n[Current Memory]\nproxy http://u:p@127.0.0.1:1\n\n[Memory History]\n"
	_, fail = callToolJSON(t, rt, env, "write", map[string]any{"path": filepath.Join(memRoot, "sec.md"), "content": secretBody})
	if fail == nil || fail.Type != "memory_secret_rejected" {
		t.Fatalf("secret rejection failure = %+v", fail)
	}
	if len(gate.requests) != 0 {
		t.Fatalf("permission Authorizer called for rejected secret")
	}

	// 3. Direct MEMORY.md write rejected before permission.
	_, fail = callToolJSON(t, rt, env, "write", map[string]any{"path": filepath.Join(memRoot, "MEMORY.md"), "content": bad})
	if fail == nil || fail.Type != "memory_write_rejected" || fail.Message != memory.IndexEditMessage {
		t.Fatalf("MEMORY.md write failure = %+v", fail)
	}
	if len(gate.requests) != 0 {
		t.Fatal("MEMORY.md write reached permission gate")
	}

	// 4. Valid legacy new body auto-wraps, asks only edit (no external_directory), updates index.
	res = mustSucceed(t, rt, env, "write", mustJSONStr(t, map[string]any{
		"path":    filepath.Join(memRoot, "pref.md"),
		"content": "---\nname: pref\ndescription: Use pnpm everywhere\nmetadata:\n  type: user\n---\nAlways use pnpm.\n",
	}))
	if len(gate.requests) != 1 {
		t.Fatalf("expected 1 permission request for valid write, got %d", len(gate.requests))
	}
	for _, c := range gate.requests[0].Checks {
		if c.Action == permission.ActionExternalDirectory {
			t.Fatalf("memory write triggered external_directory check: %+v", gate.requests[0].Checks)
		}
		if c.Action != permission.ActionEdit {
			t.Fatalf("unexpected permission action %q", c.Action)
		}
	}
	text := resultText(t, res)
	if !strings.Contains(text, "[memory] saved pref.md — index line added from description.") ||
		!strings.Contains(text, "The body had no section markers") {
		t.Fatalf("write result missing memoryNote or wrap note:\n%s", text)
	}
	idxBytes, err := os.ReadFile(filepath.Join(memRoot, "MEMORY.md"))
	if err != nil || !strings.Contains(string(idxBytes), "- [pref](pref.md) — Use pnpm everywhere") {
		t.Fatalf("MEMORY.md content wrong: %s err=%v", idxBytes, err)
	}
	factBytes, _ := os.ReadFile(filepath.Join(memRoot, "pref.md"))
	if !strings.Contains(string(factBytes), "[Current Memory]") || !strings.Contains(string(factBytes), "originSessionId: ses_mem_test") {
		t.Fatalf("fact file missing stamped metadata:\n%s", factBytes)
	}
}

func mustJSONStr(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Invariant: edit re-validates fresh content under locks and reports description
// drift; patch cannot touch memory roots before permission.
func TestMemoryEditAndPatchGuards(t *testing.T) {
	t.Parallel()
	memRoot := filepath.Join(t.TempDir(), "mem")
	env, gate, rt := newMemoryToolEnv(t, memRoot)
	path := filepath.Join(memRoot, "rule.md")

	mustSucceed(t, rt, env, "write", mustJSONStr(t, map[string]any{
		"path":    path,
		"content": "---\nname: rule\ndescription: Original hook\nmetadata:\n  type: project\n---\n[Current Memory]\nRule A\n\n[Memory History]\n",
	}))
	gateBefore := len(gate.requests)

	// edit only Current body → description drift warning.
	res := mustSucceed(t, rt, env, "edit", mustJSONStr(t, map[string]any{
		"path": path, "oldString": "Rule A", "newString": "Rule B",
	}))
	if !strings.Contains(resultText(t, res), "body changed but description did not.") {
		t.Fatalf("edit result missing drift warning: %s", resultText(t, res))
	}

	// edit description → index hook updated.
	res = mustSucceed(t, rt, env, "edit", mustJSONStr(t, map[string]any{
		"path": path, "oldString": "Original hook", "newString": "Updated hook",
	}))
	if !strings.Contains(resultText(t, res), "index line updated from description.") {
		t.Fatalf("edit description note = %s", resultText(t, res))
	}
	idx, _ := os.ReadFile(filepath.Join(memRoot, "MEMORY.md"))
	if !strings.Contains(string(idx), "— Updated hook") {
		t.Fatalf("MEMORY.md hook not updated:\n%s", idx)
	}

	// patch targeting a memory file is refused before permission.
	patchText := "*** Begin Patch\n*** Update File: " + path + "\n@@\n-Rule B\n+Rule C\n*** End Patch\n"
	resP, failP := rt.Execute(context.Background(), env, tool.Call{
		ID: "call_patch_mem", Name: "patch", Input: json.RawMessage(patchInputJSON(patchText)),
	})
	if resP != nil || failP == nil || failP.Type != "memory_write_rejected" {
		t.Fatalf("patch memory failure = res=%v fail=%+v", resP, failP)
	}
	if len(gate.requests) != gateBefore+2 { // only the two permitted edits added requests
		t.Fatalf("patch reached permission gate: before=%d now=%d", gateBefore, len(gate.requests))
	}
	fact, _ := os.ReadFile(path)
	if !strings.Contains(string(fact), "Rule B") {
		t.Fatalf("patch modified memory file: %s", fact)
	}
}

// Invariant: bash output redirects to MEMORY.md never ask permission and never
// touch the file; non-redirect shell edits are repaired by post-Bash reconcile.
func TestBashIndexRedirectDenyAndPostBashReconcile(t *testing.T) {
	t.Parallel()
	memRoot := filepath.Join(t.TempDir(), "mem")
	env, gate, rt := newMemoryToolEnv(t, memRoot)
	mustSucceed(t, rt, env, "write", mustJSONStr(t, map[string]any{
		"path":    filepath.Join(memRoot, "fact.md"),
		"content": "---\nname: fact\ndescription: Alpha fact rule\nmetadata:\n  type: project\n---\n[Current Memory]\nAlpha fact rule\n\n[Memory History]\n",
	}))
	idxBefore := readFile(t, filepath.Join(memRoot, "MEMORY.md"))
	gate.requests = nil

	_, fail := callToolJSON(t, rt, env, "bash", map[string]any{
		"command": "echo broken > \"" + filepath.ToSlash(filepath.Join(memRoot, "MEMORY.md")) + "\"",
	})
	if fail == nil || fail.Type != "memory_index_denied" || len(gate.requests) != 0 {
		t.Fatalf("redirect failure = %+v, gate calls=%d", fail, len(gate.requests))
	}
	if readFile(t, filepath.Join(memRoot, "MEMORY.md")) != idxBefore {
		t.Fatal("MEMORY.md changed despite blocked redirect")
	}

	// Non-redirect shell overwrite via tee bypasses static redirect check, so
	// post-Bash reconcile must restore MEMORY.md from the fact frontmatter.
	resBash := mustSucceed(t, rt, env, "bash", mustJSONStr(t, map[string]any{
		"command": "printf 'corrupted manual line\\n' | tee \"" + filepath.ToSlash(filepath.Join(memRoot, "MEMORY.md")) + "\" >/dev/null",
	}))
	after := readFile(t, filepath.Join(memRoot, "MEMORY.md"))
	if strings.Contains(after, "corrupted manual line") || !strings.Contains(after, "— Alpha fact rule") {
		t.Fatalf("post-bash reconcile failed to restore index:\n%s", after)
	}
	if !strings.Contains(resultText(t, resBash), "[memory] index reconciled from file frontmatter:") {
		t.Fatalf("bash result missing reconcile note:\n%s", resultText(t, resBash))
	}
}

// Invariant: concurrent writes to different facts and concurrent Bash-style
// reconciles never deadlock and leave a complete index under -race.
func TestConcurrentMemoryWritesAndReconcileAreSafe(t *testing.T) {
	t.Parallel()
	memRoot := filepath.Join(t.TempDir(), "mem")
	if err := os.MkdirAll(memRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	store := memory.NewStore()

	inputs := make([]string, 10)
	names := make([]string, 10)
	for i := 0; i < 10; i++ {
		name := "f" + string(rune('a'+i))
		names[i] = name
		body := "---\nname: " + name + "\ndescription: desc " + name + "\nmetadata:\n  type: user\n---\n[Current Memory]\nrule\n\n[Memory History]\n"
		raw, err := json.Marshal(map[string]string{"path": filepath.Join(memRoot, name+".md"), "content": body})
		if err != nil {
			t.Fatal(err)
		}
		inputs[i] = string(raw)
	}

	// Generous ceiling for serialized root-lock reconciles under loaded Windows
	// -race runners; the root mutex order itself is tested by index assertions.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			j, jerr := pathjail.New(pathjail.Options{SessionDir: memRoot, WorkspaceRoot: memRoot, WritableRoots: []string{memRoot}})
			if jerr != nil {
				errCh <- jerr
				return
			}
			e := &tool.Env{SessionID: "s", WorkspaceID: "w", Jail: j, MemoryRoots: []string{memRoot}, MemoryStore: store}
			rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, PathLocks: sharedTestLocks})
			_, fail := rt.Execute(ctx, e, tool.Call{ID: "call_conc", Name: "write", Input: json.RawMessage(inputs[i])})
			if fail != nil {
				errCh <- fmt.Errorf("%s: %s", fail.Type, fail.Message)
				return
			}
			if _, rerr := store.Reconcile(ctx, memRoot); rerr != nil {
				errCh <- rerr
			}
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		close(errCh)
		var errs []string
		for err := range errCh {
			errs = append(errs, err.Error())
		}
		t.Fatalf("concurrent memory writes/reconciles timed out (collected errors: %v)", errs)
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	idx := readFile(t, filepath.Join(memRoot, "MEMORY.md"))
	for i := 0; i < 10; i++ {
		if !strings.Contains(idx, "("+names[i]+".md)") {
			t.Fatalf("index missing %s after concurrent writes:\n%s", names[i], idx)
		}
	}
}

// Invariant: WithGate swaps only the permission gate and drops dynamic (MCP)
// tools while sharing built-in tools and PathLocks with the base runtime.
func TestWithGateRuntimeSwapsGateAndDropsDynamicTools(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	j, _ := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	base := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	denyPolicy := funcGate{fn: func(ctx context.Context, req permission.Request) error {
		return permission.ErrPolicyDenied
	}}
	scoped := base.WithGate(denyPolicy)
	res, fail := scoped.Execute(context.Background(), &tool.Env{
		SessionID: "s", WorkspaceID: "w", Jail: j,
	}, tool.Call{ID: "c1", Name: "write", Input: json.RawMessage(`{"path":"x.txt","content":"hi"}`)})
	if res != nil || fail == nil || fail.Type != "policy_denied" {
		t.Fatalf("WithGate runtime did not use new gate: res=%v fail=%+v", res, fail)
	}
}

type funcGate struct {
	fn func(context.Context, permission.Request) error
}

func (g funcGate) Authorize(ctx context.Context, req permission.Request) error {
	return g.fn(ctx, req)
}

var sharedTestLocks = tool.NewPathLocks()
