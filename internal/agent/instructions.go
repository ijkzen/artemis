package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/instruction"
	"github.com/ijkzen/artemis/protocol"
)

type instructionFileContent struct {
	path string
	body string
}

type lazyInstructionMetadata struct {
	Instruction lazyInstructionPaths `json:"instruction"`
}

type lazyInstructionPaths struct {
	Paths []string `json:"paths"`
}

// LoadInstructions injects nearby AGENTS.md files as one durable synthetic
// user message. It implements tool.InstructionLoader.
//
// The in-flight claim serializes same-session/path concurrent loads within
// this Runtime and is released when the load settles, whether it published or
// failed. The lasting dedup ledger is metadata on synthetic messages still in
// active model history: after compaction drops such a message from the model
// window, a later read discovers and injects the path again. The durable
// append never touches the inbox and never wakes an execution, so the next
// Step's rebuilt request sees the message within the current execution.
func (r *Runtime) LoadInstructions(ctx context.Context, sessionID string, paths []string) error {
	claimed := r.claimInstructions(sessionID, paths)
	if len(claimed) == 0 {
		return nil
	}
	defer r.releaseInstructions(sessionID, claimed)

	already, err := r.store.ActiveInstructionPaths(ctx, sessionID)
	if err != nil {
		return err
	}
	pending := make([]string, 0, len(claimed))
	for _, path := range claimed {
		if !already[path] {
			pending = append(pending, path)
		}
	}
	if len(pending) == 0 {
		return nil
	}

	files := make([]instructionFileContent, 0, len(pending))
	for _, path := range pending {
		if body, ok := instruction.ReadLazyContent(path); ok {
			files = append(files, instructionFileContent{path: path, body: body})
		}
	}
	if len(files) == 0 {
		return nil
	}

	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("agent: read session for lazy instructions: %w", err)
	}
	workspace, err := r.store.GetWorkspace(ctx, session.WorkspaceID)
	if err != nil {
		return fmt.Errorf("agent: read workspace for lazy instructions: %w", err)
	}

	blocks := make([]string, 0, len(files))
	labels := make([]string, 0, len(files))
	injectedPaths := make([]string, 0, len(files))
	for _, file := range files {
		blocks = append(blocks, "Instructions from: "+file.path+"\n"+file.body)
		labels = append(labels, describeInstructionPath(workspace.Root, file.path))
		injectedPaths = append(injectedPaths, file.path)
	}
	rawMetadata, err := json.Marshal(lazyInstructionMetadata{
		Instruction: lazyInstructionPaths{Paths: injectedPaths},
	})
	if err != nil {
		return fmt.Errorf("agent: encode lazy instruction metadata: %w", err)
	}
	if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventMessageCreated, &protocol.MessageCreatedData{
		MessageID:   protocol.NewID(protocol.PrefixMessage),
		Role:        protocol.MessageRoleUser,
		Text:        strings.Join(blocks, "\n\n"),
		Notice:      protocol.MessageNoticeSynthetic,
		Description: "Loaded " + strings.Join(labels, ", "),
		Metadata:    rawMetadata,
	})); err != nil {
		return fmt.Errorf("agent: persist lazy instruction message: %w", err)
	}
	return nil
}

func (r *Runtime) claimInstructions(sessionID string, paths []string) []string {
	r.instructionMu.Lock()
	defer r.instructionMu.Unlock()
	if r.instructionInFlight == nil {
		r.instructionInFlight = make(map[string]map[string]bool)
	}
	existing := r.instructionInFlight[sessionID]
	var claimed []string
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		if raw == "" {
			continue
		}
		path := filepath.Clean(raw)
		if existing[path] || seen[path] {
			continue
		}
		seen[path] = true
		if existing == nil {
			existing = make(map[string]bool)
		}
		existing[path] = true
		claimed = append(claimed, path)
	}
	if len(claimed) > 0 {
		r.instructionInFlight[sessionID] = existing
	}
	return claimed
}

func (r *Runtime) releaseInstructions(sessionID string, claimed []string) {
	r.instructionMu.Lock()
	defer r.instructionMu.Unlock()
	existing := r.instructionInFlight[sessionID]
	for _, path := range claimed {
		delete(existing, path)
	}
	if len(existing) == 0 {
		delete(r.instructionInFlight, sessionID)
	}
}

// describeInstructionPath shows paths inside the workspace root relative to
// it; paths outside (for example after moving to an external session root)
// keep their absolute form rather than emitting ".." chains. Descriptions use
// slash separators on every platform.
func describeInstructionPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}
