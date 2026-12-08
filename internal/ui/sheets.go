package ui

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The sheets are the desktop's approval and question frames: one modal card
// over the session content, carrying the ask's queue, its tool and agent
// context, every resource with its normalized value, the matched patterns,
// the exact shell program or external target, the diff, and the actions.
// The frame is non-dismissible: the ask leaves pending only through a
// decision, the server's own resolution, or a withdrawal — and a resolution
// this client did not make shows the handled-on-another-device notice.

// sheetWidth is the sheet card's width, and sheetBodyHeight the body's
// scroll cap.
const (
	sheetWidth      = 560
	sheetBodyHeight = 420
)

// sheetMeta is the tool metadata the approval sheet reads: the shell tool's
// program, working directory, and shell; the path tools' exact target; and
// the mutation tools' file diffs.
type sheetMeta struct {
	Program string      `json:"program"`
	Workdir string      `json:"workdir"`
	Shell   string      `json:"shell"`
	Path    string      `json:"path"`
	Kind    string      `json:"kind"`
	Files   []sheetFile `json:"files"`
}

// sheetFile is one previewed file mutation.
type sheetFile struct {
	File      string `json:"file"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

// sheetDraft is the sheet's memory-only input state: the optional note an
// approval's reject or a question's skip carries, and the question's
// selections and free texts. A session change or a new ask drops it.
type sheetDraft struct {
	note string
	// chosen marks one option per prompt index; free holds one free text
	// per prompt index.
	chosen map[int]map[int]bool
	free   []string
}

// sheetEntry is one pending ask in the queue's order.
type sheetEntry struct {
	id         string
	at         int64
	permission bool
}

// syncSheet mirrors the open session's pending asks into the sheet: the
// oldest ask shows, and a vanished ask becomes the notice its resolution
// carried. It runs on the UI thread every frame.
func (d *Desktop) syncSheet() {
	_, proj, ok := d.activeSession()
	entries := []sheetEntry{}
	if ok {
		entries = pendingAsks(&proj)
	}
	ask := ""
	if len(entries) > 0 {
		ask = entries[0].id
	}
	d.mu.Lock()
	previous := d.sheetAsk
	if ask != previous {
		d.sheetAsk = ask
		d.sheetDraft = newSheetDraft(proj, ask)
		delete(d.sheetSent, previous)
		if ask != "" {
			// A new decision point is a clean slate.
			d.sheetNotice = ""
		} else if ok {
			// The ask left pending: the projection carries what a watched
			// resolution said. An ask this shell settled, or one a fresh
			// sync read replaced, stays silent.
			if resolved, resolvedOK := proj.Resolved[clientcore.ID(previous)]; resolvedOK &&
				!d.sheetSent[previous] {
				d.sheetNotice = resolvedNotice(resolved)
			}
		}
	}
	d.mu.Unlock()
}

// pendingAsks merges a projection's permissions and questions into the
// queue's creation order, approvals first on a tie.
func pendingAsks(proj *clientcore.SessionProjection) []sheetEntry {
	entries := make([]sheetEntry, 0, len(proj.Permissions)+len(proj.Questions))
	for _, request := range proj.Permissions {
		entries = append(entries, sheetEntry{id: string(request.ID), at: request.CreatedAt, permission: true})
	}
	for _, question := range proj.Questions {
		entries = append(entries, sheetEntry{id: string(question.ID), at: question.CreatedAt})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].at != entries[j].at {
			return entries[i].at < entries[j].at
		}
		if entries[i].permission != entries[j].permission {
			return entries[i].permission
		}
		return entries[i].id < entries[j].id
	})
	return entries
}

// newSheetDraft builds one ask's input state, nil when no question shows
// (an approval carries only the shared note).
func newSheetDraft(proj clientcore.SessionProjection, ask string) *sheetDraft {
	draft := &sheetDraft{}
	for _, question := range proj.Questions {
		if string(question.ID) != ask {
			continue
		}
		draft.chosen = map[int]map[int]bool{}
		draft.free = make([]string, len(question.Questions))
		for i := range question.Questions {
			draft.chosen[i] = map[int]bool{}
		}
	}
	return draft
}

// resolvedNotice is the notice one watched resolution becomes. The actor's
// device ID names who acted when the reply carried one.
func resolvedNotice(resolved clientcore.ResolvedAsk) string {
	switch {
	case resolved.Cancelled:
		notice := msgNow("sheet.withdrawn", nil)
		if resolved.Reason != "" {
			notice += " (" + resolved.Reason + ")"
		}
		return notice
	case resolved.Dismissed:
		return msgNow("sheet.skipped", nil) + sheetActor(resolved.Actor)
	case resolved.Decision != "":
		return msgNow("sheet.handledDecision", map[string]any{"decision": resolved.Decision}) +
			sheetActor(resolved.Actor)
	case resolved.Answered != "":
		return msgNow("sheet.handledAnswer", map[string]any{"answer": resolved.Answered}) +
			sheetActor(resolved.Actor)
	}
	return msgNow("sheet.handled", nil)
}

// sheetActor is a resolution's actor clause.
func sheetActor(actor string) string {
	if actor == "" {
		return ""
	}
	return msgNow("sheet.by", map[string]any{"actor": actor})
}

// sheetOverlay renders the sheet card over the window while an ask shows.
// It runs inside the view build.
func (d *Desktop) sheetOverlay(c *ui.Context) {
	d.mu.Lock()
	ask := d.sheetAsk
	d.mu.Unlock()
	if ask == "" {
		return
	}
	server, proj, ok := d.activeSession()
	if !ok {
		return
	}
	t := c.Theme()
	if request, isPermission := findSheetPermission(&proj, ask); isPermission {
		d.approvalSheet(c, t, server, &proj, request)
		return
	}
	if question, isQuestion := findSheetQuestion(&proj, ask); isQuestion {
		d.questionSheet(c, t, server, &proj, question)
	}
}

// sheetFrame is the card the two sheets share: a modal backdrop, the title
// with the queue, and the actions at the bottom.
func (d *Desktop) sheetFrame(c *ui.Context, t *ui.Theme, title, queue string, body, actions func()) {
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("sheet-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Center().Background(ui.RGBA(0, 0, 0, 0.4)).Modal()
		back.Children(func() {
			ui.Column(c.Key("sheet-card")).Width(sheetWidth).MaxHeight(640).
				Padding(14, 16).Gap(10).Background(t.Background).Radius(10).
				Role(ui.RoleAlertDialog).Label(title).
				Shadow(0, 10, 30, 0, ui.RGBA(0, 0, 0, 0.3)).
				Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, title).Bold().FontSize(15)
						ui.Text(c, queue).TextColor(t.TextMuted).FontSize(12)
					})
					body()
					actions()
				})
		})
	})
}

// approvalSheet builds one approval's frame.
func (d *Desktop) approvalSheet(c *ui.Context, t *ui.Theme, server *clientcore.ServerCore,
	proj *clientcore.SessionProjection, request clientcore.PermissionRequest) {
	d.mu.Lock()
	draft := d.sheetDraft
	if draft == nil {
		draft = &sheetDraft{}
		d.sheetDraft = draft
	}
	note := &draft.note
	replying := sheetReplying(proj, request)
	alwaysHint := alwaysHint(proj, request)
	d.mu.Unlock()

	d.sheetFrame(c, t, msg(c, "sheet.approval", nil), sheetQueue(c, proj, request.ID), func() {
		ui.Scroll(c.Key("approval-body")).MaxHeight(sheetBodyHeight).Children(func() {
			ui.Column(c).Gap(10).Children(func() {
				// Tool and agent context.
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, request.Tool).Bold()
						ui.Text(c, sheetReason(c, request)).TextColor(t.TextMuted).FontSize(12)
					})
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, msg(c, "sheet.agent", map[string]any{"agent": sheetAgent(proj)})).FontSize(12)
						if model := proj.Session.Model.Or(""); model != "" {
							ui.Text(c, msg(c, "sheet.model", map[string]any{"model": model})).
								TextColor(t.TextMuted).FontSize(12)
						}
					})
				if message := request.Message.Or(""); message != "" {
					ui.Text(c, message).TextColor(t.Warning).FontSize(12)
				}
				// Every resource with its normalized value and patterns.
				for _, resource := range request.Resources {
					resource := resource
					ui.Column(c.Key("resource-row")).Gap(2).Padding(6, 8).
						Background(t.Surface).Radius(6).Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, resourceLabel(c, resource)).Bold().FontSize(13)
							ui.Text(c, resource.Resource).FontSize(13)
						})
						if len(resource.Patterns) > 0 {
							ui.Text(c, msg(c, "sheet.alwaysSaves",
								map[string]any{"patterns": strings.Join(resource.Patterns, ", ")})).TextColor(t.TextMuted).FontSize(12)
						} else {
							ui.Text(c, msg(c, "sheet.noPattern", nil)).TextColor(t.TextMuted).FontSize(12)
						}
						if resource.Action == "external_directory" {
							ui.Text(c, msg(c, "sheet.externalTarget", map[string]any{"path": resource.Resource})).
								TextColor(t.TextMuted).FontSize(12)
						}
					})
				}
				d.sheetMetadata(c, t, request)
			})
		})
	}, func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("reject-note"), note).Grow(1).Label(msg(c, "sheet.whyNot", nil)).
				Placeholder(msg(c, "sheet.noteReject", nil))
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			always := ui.Button(c.Key("always"), msg(c, "sheet.alwaysAllow", nil))
			if alwaysHint != "" {
				always.Disabled(true)
				ui.Text(c, msg(c, "sheet.alwaysUnavailable",
					map[string]any{"reason": msg(c, alwaysHint, nil)})).TextColor(t.TextMuted).FontSize(11)
			} else if always.Clicked() {
				d.replyApproval(server, proj, request, clientcore.DecisionAlways, "")
			}
			ui.Spacer(c)
			if ui.Button(c.Key("reject"), msg(c, "sheet.reject", nil)).Disabled(replying).Clicked() {
				d.replyApproval(server, proj, request, clientcore.DecisionReject, strings.TrimSpace(*note))
			}
			if ui.PrimaryButton(c.Key("allow-once"), msg(c, "sheet.allowOnce", nil)).Disabled(replying).Clicked() {
				d.replyApproval(server, proj, request, clientcore.DecisionOnce, "")
			}
		})
	})
}

// sheetMetadata renders the tool's own metadata: the exact shell program,
// the read target, and the file diffs, with the shell's workdir and shell.
func (d *Desktop) sheetMetadata(c *ui.Context, t *ui.Theme, request clientcore.PermissionRequest) {
	meta := sheetMeta{}
	if len(request.Metadata) > 0 {
		_ = json.Unmarshal(request.Metadata, &meta)
	}
	ui.Column(c.Key("sheet-meta").Key("meta")).Gap(2).Children(func() {
		if meta.Program != "" {
			ui.Text(c, msg(c, "sheet.program", map[string]any{"program": meta.Program})).FontSize(13)
		}
		if meta.Workdir != "" {
			ui.Text(c, msg(c, "sheet.workdir", map[string]any{"path": meta.Workdir})).TextColor(t.TextMuted).FontSize(12)
		}
		if meta.Shell != "" {
			ui.Text(c, msg(c, "sheet.shell", map[string]any{"shell": meta.Shell})).TextColor(t.TextMuted).FontSize(12)
		}
		if meta.Path != "" {
			kind := meta.Kind
			if kind == "" {
				kind = "file"
			}
			ui.Text(c, msg(c, "sheet.target", map[string]any{"path": meta.Path, "kind": kind})).FontSize(13)
		}
		for fi, file := range meta.Files {
			fi, file := fi, file
			ui.Column(c.Key("diff-file-" + itoa(fi))).Gap(2).Children(func() {
				ui.Text(c, file.File+" — "+file.Status+
					" (+"+itoa(file.Additions)+" −"+itoa(file.Deletions)+")").FontSize(12)
				for _, line := range strings.Split(file.Patch, "\n") {
					if line == "" {
						continue
					}
					text := ui.Text(c, line).FontSize(12)
					switch {
					case strings.HasPrefix(line, "+"):
						text.TextColor(t.Success)
					case strings.HasPrefix(line, "-"):
						text.TextColor(t.Danger)
					default:
						text.TextColor(t.TextMuted)
					}
				}
			})
		}
	})
}

// questionSheet builds one question's frame.
func (d *Desktop) questionSheet(c *ui.Context, t *ui.Theme, server *clientcore.ServerCore,
	proj *clientcore.SessionProjection, question clientcore.Question) {
	d.mu.Lock()
	draft := d.sheetDraft
	if draft == nil {
		draft = newSheetDraft(*proj, string(question.ID))
		d.sheetDraft = draft
	}
	_, replying := proj.ReplyingRequests[question.ID]
	d.mu.Unlock()

	// note rides the draft: the skip's optional message.
	note := &draft.note

	d.sheetFrame(c, t, msg(c, "sheet.question", nil), sheetQueue(c, proj, question.ID), func() {
		ui.Scroll(c.Key("question-body")).MaxHeight(sheetBodyHeight).Children(func() {
			ui.Column(c).Gap(10).Children(func() {
				for i, prompt := range question.Questions {
					i, prompt := i, prompt
					ui.Column(c.Key("prompt-row")).Gap(4).Children(func() {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, prompt.Header).Bold().FontSize(13)
							ui.Text(c, prompt.Question).FontSize(13)
						})
						for j, option := range prompt.Options {
							j, option := j, option
							chosen := draft.chosen[i][j]
							button := ui.Button(c.Key("opt-"+itoa(i)+"-"+itoa(j)), option.Label)
							if chosen {
								button.Background(t.Accent)
							}
							if button.Clicked() {
								d.mu.Lock()
								if prompt.Multiple {
									draft.chosen[i][j] = !draft.chosen[i][j]
								} else {
									draft.chosen[i] = map[int]bool{j: true}
								}
								d.mu.Unlock()
							}
							if description := option.Description.Or(""); description != "" {
								ui.Text(c, description).TextColor(t.TextMuted).FontSize(11)
							}
						}
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.TextInput(c.Key("free-"+itoa(i)), &draft.free[i]).Grow(1).
								Label(msg(c, "sheet.ownAnswer", nil)).
								Placeholder(msg(c, "sheet.ownAnswerHint", nil))
						})
					})
				}
			})
		})
	}, func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("skip-note"), note).Grow(1).Label(msg(c, "sheet.whyNot", nil)).
				Placeholder(msg(c, "sheet.noteSkip", nil))
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Button(c.Key("skip"), msg(c, "sheet.skip", nil)).Disabled(replying).Clicked() {
				d.answerQuestion(server, proj, question, nil, true, strings.TrimSpace(*note))
			}
			ui.Spacer(c)
			if ui.PrimaryButton(c.Key("answer"), msg(c, "sheet.answer", nil)).Disabled(replying).Clicked() {
				d.answerQuestion(server, proj, question, draftAnswers(*proj, question, draft), false, "")
			}
		})
	})
}

// draftAnswers assembles the reply's per-prompt answer arrays: the chosen
// options, plus the free text — which replaces the choice on a
// single-select prompt, the way the server refuses two values there.
func draftAnswers(proj clientcore.SessionProjection, question clientcore.Question, draft *sheetDraft) [][]string {
	answers := make([][]string, len(question.Questions))
	for i, prompt := range question.Questions {
		var values []string
		for j, option := range prompt.Options {
			if draft != nil && draft.chosen[i][j] {
				values = append(values, option.Label)
			}
		}
		if draft != nil && i < len(draft.free) {
			if free := strings.TrimSpace(draft.free[i]); free != "" {
				if !prompt.Multiple {
					values = nil
				}
				values = append(values, free)
			}
		}
		answers[i] = values
	}
	return answers
}

// replyApproval sends one approval reply through the core's overlay and
// settles the sheet on the result. It runs off the UI thread; the result
// lands on it.
func (d *Desktop) replyApproval(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	request clientcore.PermissionRequest, decision clientcore.Decision, note string) {
	d.mu.Lock()
	if d.sheetSent == nil {
		d.sheetSent = map[string]bool{}
	}
	d.sheetSent[string(request.ID)] = true
	d.mu.Unlock()
	result := server.ReplyPermission(context.Background(), proj.Session.ID, request.ID, decision, note)
	go func() {
		settle := <-result
		d.onMain(func() { d.sheetReplySettled(settle) })
	}()
}

// answerQuestion sends one question reply the way replyApproval does.
func (d *Desktop) answerQuestion(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	question clientcore.Question, answers [][]string, dismissed bool, note string) {
	d.mu.Lock()
	if d.sheetSent == nil {
		d.sheetSent = map[string]bool{}
	}
	d.sheetSent[string(question.ID)] = true
	d.mu.Unlock()
	result := server.ReplyQuestion(context.Background(), proj.Session.ID, question.ID,
		answers, dismissed, note)
	go func() {
		settle := <-result
		d.onMain(func() { d.sheetReplySettled(settle) })
	}()
}

// sheetReplySettled shows the handled-elsewhere notice when another client's
// reply won. An applied reply stays silent: the ask vanishes and the sheet
// with it.
func (d *Desktop) sheetReplySettled(settle clientcore.ReplyResult) {
	if settle.Outcome != clientcore.ReplyAlreadyAnswered {
		return
	}
	notice := msgNow("sheet.handled", nil)
	if winner := settle.Winner; winner != nil {
		switch {
		case winner.Decision != "":
			notice = msgNow("sheet.handledDecision", map[string]any{"decision": winner.Decision})
		case winner.Message != "":
			notice = msgNow("sheet.handledDecision", map[string]any{"decision": winner.Message})
		}
		if winner.Actor != "" {
			notice += sheetActor(winner.Actor)
		}
	}
	d.mu.Lock()
	d.sheetNotice = notice
	d.mu.Unlock()
}

// clearSheet drops the sheet state: a session or server change carries
// nothing over.
func (d *Desktop) clearSheet() {
	d.mu.Lock()
	d.sheetAsk = ""
	d.sheetDraft = nil
	d.sheetNotice = ""
	d.sheetSent = nil
	d.mu.Unlock()
}

// findSheetPermission locates one pending permission by ID.
func findSheetPermission(proj *clientcore.SessionProjection, id string) (clientcore.PermissionRequest, bool) {
	for _, request := range proj.Permissions {
		if string(request.ID) == id {
			return request, true
		}
	}
	return clientcore.PermissionRequest{}, false
}

// findSheetQuestion locates one pending question by ID.
func findSheetQuestion(proj *clientcore.SessionProjection, id string) (clientcore.Question, bool) {
	for _, question := range proj.Questions {
		if string(question.ID) == id {
			return question, true
		}
	}
	return clientcore.Question{}, false
}

// sheetQueue is the queue line: the shown ask's place, and what else waits.
func sheetQueue(c *ui.Context, proj *clientcore.SessionProjection, shown clientcore.ID) string {
	entries := pendingAsks(proj)
	approvals, questions := 0, 0
	for _, entry := range entries {
		if entry.permission {
			approvals++
		} else {
			questions++
		}
	}
	place := 1
	for i, entry := range entries {
		if entry.id == string(shown) {
			place = i + 1
			break
		}
	}
	parts := []string{msg(c, "sheet.queue", map[string]any{"place": place, "total": len(entries)})}
	if approvals > 0 && questions > 0 {
		parts = append(parts, msg(c, "sheet.queue.counts", map[string]any{
			"approvals": msg(c, "shell.pending.approvals", map[string]any{"count": approvals}),
			"questions": msg(c, "shell.pending.questions", map[string]any{"count": questions}),
		}))
	}
	return strings.Join(parts, " · ")
}

// sheetReason is an approval's why.
func sheetReason(c *ui.Context, request clientcore.PermissionRequest) string {
	reason := string(request.Reason)
	if reason == "" {
		return msg(c, "sheet.asked", nil)
	}
	return reason
}

// sheetAgent is the open session's agent profile for the context row.
func sheetAgent(proj *clientcore.SessionProjection) string {
	if agent := proj.Session.AgentID.Or(""); agent != "" {
		return agent
	}
	return "default"
}

// sheetReplying reports whether one of this shell's replies for the ask is
// in flight, so the actions hold still until the overlay reconciles.
func sheetReplying(proj *clientcore.SessionProjection, request clientcore.PermissionRequest) bool {
	if request.ID != "" {
		if _, replying := proj.ReplyingRequests[request.ID]; replying {
			return true
		}
	}
	return false
}

// alwaysHint is why Always is disabled, empty when it is not: a required
// ask, one the server already refused Always for, or one whose resources
// carry no deterministic pattern. The result names a catalog key.
func alwaysHint(proj *clientcore.SessionProjection, request clientcore.PermissionRequest) string {
	if request.Required {
		return "sheet.required"
	}
	if _, refused := proj.AlwaysUnavailable[request.ID]; refused {
		return "sheet.serverRefused"
	}
	for _, resource := range request.Resources {
		if len(resource.Patterns) == 0 {
			return "sheet.noPattern"
		}
	}
	return ""
}

// resourceLabel is one resource's action display.
func resourceLabel(c *ui.Context, resource clientcore.PermissionResource) string {
	switch resource.Action {
	case "external_directory":
		return msg(c, "sheet.externalDirectory", nil)
	case "read", "edit", "write", "shell", "subagent", "skill", "question", "todo":
		return strings.ToUpper(resource.Action[:1]) + resource.Action[1:]
	}
	return resource.Action
}
