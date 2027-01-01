package tool_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// TestAdditionalRootsSkipExternalDirectoryChecks proves that tool calls
// (file write, read, and shell workdir) inside a session's additional roots
// do NOT synthesize an external_directory permission check, while paths
// outside all trusted roots still do, and worktree sessions still treat the
// main checkout as external.
func TestAdditionalRootsSkipExternalDirectoryChecks(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sessionDir := filepath.Join(base, "primary")
	addDir := filepath.Join(base, "sibling")
	mainCheckout := filepath.Join(base, "main-checkout")
	wtDir := filepath.Join(base, "worktree")
	for _, d := range []string{sessionDir, addDir, mainCheckout, wtDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	seedFile := filepath.Join(addDir, "note.txt")
	if err := os.WriteFile(seedFile, []byte("side file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	jail, err := pathjail.New(pathjail.Options{
		SessionDir:      sessionDir,
		WorkspaceRoot:   sessionDir,
		AdditionalRoots: []string{addDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	gate := &fakeGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail}

	hasAction := func(reqs []permission.Request, action string) bool {
		for _, r := range reqs {
			for _, c := range r.Checks {
				if c.Action == action {
					return true
				}
			}
		}
		return false
	}

	// Write inside additional root: edit check yes, external_directory no.
	mustSucceed(t, rt, env, "write", `{"path":`+quote(filepath.Join(addDir, "out.txt"))+`,"content":"ok\n"}`)
	if hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("write inside additional root emitted external_directory checks: %+v", gate.requests)
	}
	if !hasAction(gate.requests, permission.ActionEdit) {
		t.Errorf("write inside additional root must still run edit permission rules")
	}

	// Read inside additional root: no external_directory.
	gate.requests = nil
	mustSucceed(t, rt, env, "read", `{"path":`+quote(seedFile)+`}`)
	if hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("read inside additional root emitted external_directory checks: %+v", gate.requests)
	}

	// Shell with workdir inside additional root: no external_directory.
	gate.requests = nil
	mustSucceed(t, rt, env, "bash", `{"command":"pwd","workdir":`+quote(addDir)+`}`)
	if hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("shell workdir inside additional root emitted external_directory checks: %+v", gate.requests)
	}

	// Shell cd into additional root: no external_directory.
	gate.requests = nil
	mustSucceed(t, rt, env, "bash", `{"command":`+quote("cd "+addDir+" && pwd")+`}`)
	if hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("shell cd into additional root emitted external_directory checks: %+v", gate.requests)
	}

	// Outside all roots still asks external_directory (control fixture).
	gate.requests = nil
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	mustSucceed(t, rt, env, "write", `{"path":`+quote(outsideFile)+`,"content":"outside\n"}`)
	if !hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("control write outside all roots must emit external_directory")
	}

	// Worktree session jail: main checkout remains external even though it is
	// the project's WorkspaceRoot.
	wtJail, err := pathjail.New(pathjail.Options{
		SessionDir:           wtDir,
		WorkspaceRoot:        mainCheckout,
		ExcludeWorkspaceRoot: true,
		AdditionalRoots:      []string{addDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	wtEnv := &tool.Env{SessionID: "ses_wt", WorkspaceID: "ws_1", Jail: wtJail}
	gate.requests = nil
	mustSucceed(t, rt, wtEnv, "write", `{"path":`+quote(filepath.Join(mainCheckout, "main-edit.txt"))+`,"content":"x\n"}`)
	if !hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("worktree session writing main checkout must still ask external_directory")
	}
	gate.requests = nil
	mustSucceed(t, rt, wtEnv, "write", `{"path":`+quote(filepath.Join(addDir, "wt-sibling.txt"))+`,"content":"x\n"}`)
	if hasAction(gate.requests, permission.ActionExternalDirectory) {
		t.Errorf("worktree session writing sibling additional root must not ask external_directory")
	}
}
