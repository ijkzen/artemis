package tool

import (
	"context"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/protocol"
)

func memoryStoreFor(env *Env) *memory.Store {
	if env != nil && env.MemoryStore != nil {
		return env.MemoryStore
	}
	return memory.DefaultStore()
}

func memoryIndexRoot(env *Env, canonical string) string {
	if env == nil || len(env.MemoryRoots) == 0 {
		return ""
	}
	for _, r := range env.MemoryRoots {
		if memory.IsIndexPath(r, canonical) {
			return r
		}
	}
	return ""
}

func memoryFactRoot(env *Env, canonical string) string {
	if env == nil || len(env.MemoryRoots) == 0 {
		return ""
	}
	r := memory.ContainingRoot(env.MemoryRoots, canonical)
	if r != "" && memory.IsFactPath(r, canonical) {
		return r
	}
	return ""
}

func prepareMemoryForTool(env *Env, root, canonical, content string, prev *string) (*memory.PreparedFact, *Error) {
	p, rej := memory.PrepareFact(root, canonical, content, prev, env.SessionID, time.Now())
	if rej != nil {
		return nil, &Error{Type: rej.Code, Message: rej.Message}
	}
	return &p, nil
}

func legacyWrapSuffix(p *memory.PreparedFact) string {
	if p == nil {
		return ""
	}
	if p.ConvertedFromLegacy {
		return " This file was in the old single-body layout; its body now sits under `[Current Memory]`, followed by an empty `[Memory History]`."
	}
	if p.WrappedNewFile {
		return " The body had no section markers; it now sits under `[Current Memory]`, followed by an empty `[Memory History]`."
	}
	return ""
}

// afterBashMemory reconciles all Env.MemoryRoots after a non-read-only bash run.
func afterBashMemory(ctx context.Context, env *Env, command string, posixGrammar bool, res *Result) *Result {
	if env == nil || len(env.MemoryRoots) == 0 || ctx.Err() != nil || res == nil {
		return res
	}
	if memory.IsReadOnlyBash(command, posixGrammar) {
		return res
	}
	store := memoryStoreFor(env)
	seen := map[string]bool{}
	var notes []string
	for _, root := range env.MemoryRoots {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		r, err := store.Reconcile(ctx, root)
		if err != nil {
			continue
		}
		if note := memory.FormatShellNote(r); note != "" {
			notes = append(notes, note)
		}
	}
	if len(notes) == 0 {
		return res
	}
	noteText := strings.Join(notes, "\n")
	for i := len(res.Content) - 1; i >= 0; i-- {
		if res.Content[i].Type == "text" {
			res.Content[i].Text += "\n" + noteText
			return res
		}
	}
	res.Content = append(res.Content, protocol.ToolContentPart{Type: "text", Text: noteText})
	return res
}
