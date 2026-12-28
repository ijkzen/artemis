package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

type allowAllGate struct{}

func (allowAllGate) Authorize(context.Context, permission.Request) error { return nil }

func joinedText(res *tool.Result) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range res.Content {
		if part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

// Invariant: read participates in the same per-path PathLocks as edit/write,
// so an in-progress write transaction blocks read and concurrent read+edit
// calls never observe a truncated or half-written file (P1-4).
func TestReadHonorsPathWriteLockAndConcurrentReadsDoNotTear(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	locks := tool.NewPathLocks()
	env.Locks = locks

	// One shared tool.Runtime, as the daemon shares one across tool calls.
	rt := tool.NewRuntime(tool.Options{Gate: allowAllGate{}})

	target, err := env.Jail.Resolve("note.txt")
	if err != nil {
		t.Fatal(err)
	}
	unlock := locks.Lock(target.Canonical)

	done := make(chan string, 1)
	go func() {
		res, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_read_locked", Name: "read", Input: json.RawMessage(`{"path":"note.txt"}`),
		})
		if failure != nil {
			done <- "FAILURE:" + failure.Message
			return
		}
		done <- joinedText(res)
	}()

	select {
	case got := <-done:
		unlock()
		t.Fatalf("read completed while the path write lock was held (got %q)", got)
	case <-time.After(150 * time.Millisecond):
	}
	unlock()

	select {
	case got := <-done:
		if !strings.Contains(got, strings.Repeat("a", 400)) {
			t.Fatalf("read after unlock = %q, want full content", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read did not resume after write lock release")
	}

	// Concurrent read + edit stress under -race: a reader must always see one
	// complete version of the file, never the Truncate(0)+Write gap.
	aStr := strings.Repeat("a", 400)
	bStr := strings.Repeat("b", 400)
	var counter atomic.Int64
	stop := make(chan struct{})
	errs := make(chan string, 16)
	report := func(msg string) {
		select {
		case errs <- msg:
		default:
		}
	}

	var readerWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				id := fmt.Sprintf("call_r_%d", counter.Add(1))
				res, failure := rt.Execute(context.Background(), env, tool.Call{
					ID: id, Name: "read", Input: json.RawMessage(`{"path":"note.txt"}`),
				})
				if failure != nil {
					report("read failure: " + failure.Message)
					return
				}
				txt := joinedText(res)
				hasA := strings.Contains(txt, aStr)
				hasB := strings.Contains(txt, bStr)
				if hasA == hasB {
					report("torn read observed (len=" + fmt.Sprint(len(txt)) + ")")
					return
				}
			}
		}()
	}

	var writerWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		writerWG.Add(1)
		go func() {
			defer writerWG.Done()
			for n := 0; n < 200; n++ {
				oldS, newS := aStr, bStr
				if n%2 == 1 {
					oldS, newS = newS, oldS
				}
				raw, _ := json.Marshal(map[string]any{"path": "note.txt", "oldString": oldS, "newString": newS})
				id := fmt.Sprintf("call_e_%d", counter.Add(1))
				_, failure := rt.Execute(context.Background(), env, tool.Call{
					ID: id, Name: "edit", Input: raw,
				})
				if failure != nil && failure.Type != "old_string_not_found" {
					// old_string_not_found is legitimate when two writers race
					// between Prepare and Run; tearing/permission errors are not.
					report("unexpected edit failure: " + failure.Type + ": " + failure.Message)
					return
				}
			}
		}()
	}
	writerWG.Wait()
	close(stop)
	readerWG.Wait()

	select {
	case msg := <-errs:
		t.Fatal(msg)
	default:
	}
}
