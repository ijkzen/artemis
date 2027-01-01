package daemon

// Command expansion: a prompt that starts with "/<command ID>" is expanded
// server-side before it enters the inbox. The expanded text is the user
// message the model sees, so the command's instructions land at the
// conversation tail and never in the pinned system prefix.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/childenv"
	commandpkg "github.com/ijkzen/artemis/internal/command"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// commandShellTimeout bounds one command-template shell block. A block is a
// prompt-expansion helper, not a job.
const commandShellTimeout = 2 * time.Minute

// ListWorkspaceCommands implements GET /api/v1/workspaces/{id}/commands. It
// reads the same catalog a prompt's slash command expands through, so a
// client's menu offers what the server admits. A handler without the
// definitions resolver reports the empty catalog: expansion stays off with
// it, so nothing would match.
func (h *Handler) ListWorkspaceCommands(ctx context.Context, params protocol.ListWorkspaceCommandsParams) (*protocol.CommandList, error) {
	list := &protocol.CommandList{Items: []protocol.CommandSummary{}}
	if h.contexts == nil {
		return list, nil
	}
	set, err := h.contexts.DefinitionsForSession(ctx, string(params.ID), string(params.SessionID.Or("")))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	ids := make([]string, 0, len(set.Commands))
	for id := range set.Commands {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	list.Items = make([]protocol.CommandSummary, 0, len(ids))
	for _, id := range ids {
		command := set.Commands[id]
		item := protocol.CommandSummary{ID: id}
		if command.Description != "" {
			item.Description = protocol.NewOptString(command.Description)
		}
		if command.ArgumentHint != "" {
			item.ArgumentHint = protocol.NewOptString(command.ArgumentHint)
		}
		list.Items = append(list.Items, item)
	}
	return list, nil
}

// ListWorkspaceSkills implements GET /api/v1/workspaces/{id}/skills. It is
// the slash menu's skills section: the workspace's skill definitions — the
// same catalog the skill tool activates through — by ID. A handler without
// the definitions resolver reports the empty catalog: nothing would
// activate with it.
func (h *Handler) ListWorkspaceSkills(ctx context.Context, params protocol.ListWorkspaceSkillsParams) (*protocol.SkillList, error) {
	list := &protocol.SkillList{Items: []protocol.SkillSummary{}}
	if h.contexts == nil {
		return list, nil
	}
	set, err := h.contexts.DefinitionsForSession(ctx, string(params.ID), string(params.SessionID.Or("")))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	ids := make([]string, 0, len(set.Skills))
	for id := range set.Skills {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	list.Items = make([]protocol.SkillSummary, 0, len(ids))
	for _, id := range ids {
		skill := set.Skills[id]
		item := protocol.SkillSummary{ID: id}
		if skill.Name != "" && skill.Name != id {
			item.Name = protocol.NewOptString(skill.Name)
		}
		if skill.Description != "" {
			item.Description = protocol.NewOptString(skill.Description)
		}
		list.Items = append(list.Items, item)
	}
	return list, nil
}

// commandOutputLimit bounds the bytes captured from one shell block. The
// command package truncates the injected text to command.MaxShellOutput; the
// larger capture keeps the truncation notice meaningful.
const commandOutputLimit = commandpkg.MaxShellOutput * 4

// splitCommandPrompt splits "/id arguments" into the command token and its
// arguments. The token is the first whitespace-delimited word, so a
// path-derived ID such as "ops/deploy" stays whole. ok is false when text is
// not a slash command.
func splitCommandPrompt(text string) (id, arguments string, ok bool) {
	if !strings.HasPrefix(text, "/") || len(text) == 1 {
		return "", "", false
	}
	rest := text[1:]
	index := strings.IndexAny(rest, " \t\r\n")
	if index < 0 {
		return rest, "", rest != ""
	}
	id = rest[:index]
	if id == "" {
		return "", "", false
	}
	return id, strings.TrimLeft(rest[index:], " \t\r\n"), true
}

// expandCommandPrompt expands a slash-command prompt through the session's
// resolved command catalog. It reports ok=false when the text is not a known
// command, in which case the prompt is admitted verbatim.
func (h *Handler) expandCommandPrompt(ctx context.Context, session *state.Session, clientID, text string) (expanded, commandID string, ok bool, err error) {
	if h.contexts == nil {
		return "", "", false, nil
	}
	id, arguments, isCommand := splitCommandPrompt(text)
	if !isCommand {
		return "", "", false, nil
	}
	snapshot, err := h.contexts.Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: session.ID, WorkspaceID: session.WorkspaceID,
	})
	if err != nil {
		return "", "", false, err
	}
	if _, known := snapshot.Commands[id]; !known {
		return "", "", false, nil
	}
	// An idempotent retry must not run the command's shell blocks twice: the
	// first admission already stored the expansion.
	if clientID != "" {
		if existing, getErr := h.store.GetMessage(ctx, clientID); getErr == nil &&
			existing.SessionID == session.ID && existing.Role == protocol.MessageRoleUser {
			return existing.Text, id, true, nil
		}
	}
	shellPath := ""
	if h.config != nil {
		if workspace, getErr := h.store.GetWorkspace(ctx, session.WorkspaceID); getErr == nil {
			shellPath = h.config.Resolve(workspace.Root).Settings.Shell.Path
		}
	}
	runner := &commandShell{
		dir:          session.Directory,
		shellPath:    shellPath,
		searchBinDir: h.searchBinDir,
		sessionID:    session.ID,
		workspaceID:  session.WorkspaceID,
		agentID:      session.AgentID,
	}
	// A block's permission ask needs a valid call_ toolCallID on the wire and
	// a command block has no model tool call; the command package mints one
	// per block, so ToolCallID stays unset here.
	expansion, err := snapshot.ExpandCommand(ctx, id, arguments, commandpkg.Options{
		SessionID:   session.ID,
		WorkspaceID: session.WorkspaceID,
		Gate:        h.gate,
		RunShell:    runner,
	})
	if err != nil {
		return "", "", false, commandExpansionError(id, err)
	}
	return expansion.Prompt, id, true, nil
}

// commandExpansionError maps an expansion failure to the wire envelope. The
// message names the command but never the template's shell text.
func commandExpansionError(id string, err error) error {
	switch {
	case errors.Is(err, commandpkg.ErrUnterminated):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "command_invalid",
			fmt.Sprintf("command %q has an unterminated shell block", id))
	case errors.Is(err, permission.ErrPolicyDenied), errors.Is(err, permission.ErrDeniedByRule):
		return apierr.New(http.StatusForbidden, apierr.TypeForbidden, "command_denied",
			fmt.Sprintf("a shell block in command %q is denied", id))
	case errors.Is(err, permission.ErrCancelled):
		return apierr.New(http.StatusConflict, apierr.TypeConflict, "command_cancelled",
			fmt.Sprintf("a shell block in command %q was cancelled before it ran", id))
	}
	var rejected *permission.RejectedError
	if errors.As(err, &rejected) {
		return apierr.New(http.StatusForbidden, apierr.TypeForbidden, "command_denied",
			fmt.Sprintf("a shell block in command %q was rejected", id))
	}
	if errors.Is(err, commandpkg.ErrShellUnavailable) {
		return apierr.Internal()
	}
	return apierr.New(http.StatusBadGateway, apierr.TypeUnavailable, "command_failed",
		fmt.Sprintf("command %q could not be expanded", id))
}

// commandShell runs one permission-approved command-template shell block. It
// uses the same sanitized environment, process group, and working directory
// rules as the shell tool.
type commandShell struct {
	dir          string
	shellPath    string
	searchBinDir string
	sessionID    string
	workspaceID  string
	agentID      string
}

// Run executes one block in the session directory and returns its output. A
// nonzero exit is the block's own result and reaches the prompt with its exit
// notice; a spawn failure, timeout, or cancellation fails the expansion.
func (r *commandShell) Run(ctx context.Context, script string) (string, error) {
	shell, shellErr := tool.ResolveShell(r.shellPath)
	if shellErr != nil {
		return "", errors.New("the configured shell is unavailable")
	}
	runCtx, cancel := context.WithTimeout(ctx, commandShellTimeout)
	defer cancel()

	command := exec.Command(shell.Path, shell.CommandArgs(script)...)
	command.Dir = r.dir
	command.Env = childenv.Build(os.Environ(), childenv.Options{
		BinDirs:     []string{r.searchBinDir},
		SessionID:   r.sessionID,
		WorkspaceID: r.workspaceID,
		AgentID:     r.agentID,
	})
	procgroup.Configure(command)
	output := &commandOutput{limit: commandOutputLimit}
	command.Stdout = output
	command.Stderr = output
	command.Stdin = nil
	if err := command.Start(); err != nil {
		return "", errors.New("the shell block could not start")
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(done)
	}()
	select {
	case <-done:
		text := output.String()
		if waitErr == nil {
			return text, nil
		}
		code, signal := procgroup.ExitStatus(waitErr)
		switch {
		case signal != "":
			return strings.TrimRight(text, "\r\n") + "\nKilled by " + signal, nil
		case code != nil:
			return strings.TrimRight(text, "\r\n") + fmt.Sprintf("\nExited with code %d", *code), nil
		}
		return "", errors.New("the shell block failed")
	case <-runCtx.Done():
		procgroup.Kill(command, procgroup.KillGrace)
		select {
		case <-done:
		case <-time.After(procgroup.KillGrace + procgroup.DrainGrace):
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("the shell block timed out")
	}
}

// commandOutput collects a block's output up to limit bytes. A write past the
// limit is accepted and dropped, so the child never blocks on a full pipe.
type commandOutput struct {
	mu    sync.Mutex
	body  []byte
	limit int
}

func (o *commandOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	remaining := o.limit - len(o.body)
	if remaining > 0 {
		if remaining > len(p) {
			remaining = len(p)
		}
		o.body = append(o.body, p[:remaining]...)
	}
	return len(p), nil
}

func (o *commandOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.body)
}
