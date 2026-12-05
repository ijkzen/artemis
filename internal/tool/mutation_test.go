package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// executeTool runs one named tool call against a runtime and environment.
func executeTool(t *testing.T, runtime *tool.Runtime, env *tool.Env, name, input string) (*tool.Result, *tool.Failure) {
	t.Helper()
	return runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: name, Input: json.RawMessage(input),
	})
}

// mustSucceed runs a call and fails the test on a tool failure.
func mustSucceed(t *testing.T, runtime *tool.Runtime, env *tool.Env, name, input string) *tool.Result {
	t.Helper()
	result, failure := executeTool(t, runtime, env, name, input)
	if failure != nil {
		t.Fatalf("%s failed: %+v", name, failure)
	}
	return result
}

// hookGate records requests and runs a hook between Prepare and Run, which is
// where a real permission ask spends its wait.
type hookGate struct {
	requests []permission.Request
	hook     func(permission.Request)
}

func (g *hookGate) Authorize(_ context.Context, req permission.Request) error {
	g.requests = append(g.requests, req)
	if g.hook != nil {
		g.hook(req)
	}
	return nil
}

// readFile returns a file's bytes.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// canonicalPath resolves every symlink in path.
func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks %s: %v", path, err)
	}
	return canonical
}

// fileDiffList decodes the files metadata both a permission ask and a tool
// result carry.
type fileDiffList struct {
	Files []struct {
		File           string `json:"file"`
		Status         string `json:"status"`
		Additions      int    `json:"additions"`
		Deletions      int    `json:"deletions"`
		Patch          string `json:"patch"`
		PatchTruncated bool   `json:"patchTruncated"`
	} `json:"files"`
}

func decodeDiffs(t *testing.T, raw json.RawMessage) fileDiffList {
	t.Helper()
	var list fileDiffList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode files metadata: %v", err)
	}
	return list
}
