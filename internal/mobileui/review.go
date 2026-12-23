package mobileui

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The review tab: the mobile port of the desktop side pane's Review tab.
// The shell owns one session's fetch state per scope; the shared
// clientui.ReviewPane renders one snapshot of it, and the staged revert
// rides above the list with its diff the way the desktop's review renders
// it.

// reviewNoServer is the review fetch's marker for a connection that is not
// up yet, rendered as the localized offline copy.
const reviewNoServer = "no_server"

// mobileReviewState is one session's review fetch, guarded by mu like the
// desktop's reviewState.
type mobileReviewState struct {
	loading  bool
	fetched  bool
	notGit   bool
	scope    string
	errText  string
	files    []clientui.SessionChangeFile
	expanded map[string]bool
}

// reviewTabView renders the panel's review tab: the staged revert's banner
// and diff while one is staged, otherwise the live changes list in its
// fetch states. The fetch starts when the tab shows and the session's read
// is missing or stale.
func (m *Mobile) reviewTabView(c *ui.Context) {
	_, proj, ok := m.activeSession()
	if !ok {
		ui.Text(c, msg(c, "review.noSession", nil)).TextColor(c.Theme().TextMuted)
		return
	}
	session := proj.Session.ID
	if revert := proj.Revert; revert != nil {
		banner := msg(c, "panel.revertStaged", map[string]any{"count": len(revert.Files)})
		ui.Column(c.Key("review-staged")).Grow(1).Gap(8).Children(func() {
			ui.Column(c).FillWidth().Gap(8).Padding(8).Background(c.Theme().Warning).
				Radius(8).Role(ui.RoleStatus).Label(banner).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, icons.GitBranch).FontSize(14)
					ui.Text(c, banner).FontSize(12).Grow(1).SingleLine()
				})
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					if ui.Button(c.Key("review-staged-commit"), msg(c, "panel.commitRevert", nil)).Height(44).Clicked() {
						m.commitRevert(string(proj.Session.ID), string(revert.SnapshotID))
					}
					if ui.Button(c.Key("review-staged-cancel"), msg(c, "panel.cancelRevert", nil)).Height(44).Clicked() {
						m.clearRevert(string(proj.Session.ID))
					}
				})
			})
			m.groupedDiff(c, revert.Diff)
		})
		return
	}
	m.maybeFetchReview(session)
	m.mu.Lock()
	st := m.reviewBySession[string(session)]
	data := clientui.ReviewViewData{Scope: m.reviewScope, Expanded: map[string]bool{}}
	if st != nil {
		data.Loading = st.loading
		data.NotGit = st.notGit
		data.Files = st.files
		for path, open := range st.expanded {
			data.Expanded[path] = open
		}
		if st.errText != "" {
			if st.errText == reviewNoServer {
				data.Failure = msg(c, "review.noServer", nil)
			} else {
				data.Failure = msg(c, "review.error.detail", map[string]any{"detail": st.errText})
			}
		}
	}
	m.mu.Unlock()
	clientui.ReviewPane(c, data, clientui.ReviewPaneOptions{
		Density: clientui.DensityComfortable,
		Scope:   &m.reviewScope,
		OnScope: func() {
			m.fetchReview(session, m.reviewScope, true)
		},
		OnRefresh: func() {
			m.fetchReview(session, m.reviewScope, true)
		},
		OnRetry: func() {
			m.fetchReview(session, m.reviewScope, true)
		},
		OnToggle: func(path string, expand bool) {
			m.mu.Lock()
			if st := m.reviewBySession[string(session)]; st != nil {
				if st.expanded == nil {
					st.expanded = map[string]bool{}
				}
				st.expanded[path] = expand
			}
			m.mu.Unlock()
		},
	})
}

// maybeFetchReview starts the review tab's read when it has none: the tab
// showing with no fetch for the session, or a scope the state does not
// carry yet. A session whose revert is staged reads nothing: its worktree
// is the staged target.
func (m *Mobile) maybeFetchReview(session clientcore.ID) {
	m.mu.Lock()
	if m.reviewBySession == nil {
		m.reviewBySession = map[string]*mobileReviewState{}
	}
	st := m.reviewBySession[string(session)]
	need := st == nil || !st.fetched && !st.loading && !st.notGit && st.errText == ""
	scope := m.reviewScope
	if st != nil && !need {
		need = !st.loading && st.fetched && st.scope != scope
	}
	m.mu.Unlock()
	if need {
		m.fetchReview(session, scope, false)
	}
}

// fetchReview reads one session's changes off the connection. The busy
// mark keeps a re-entry from starting a second fetch; the result reports
// back through onMain.
func (m *Mobile) fetchReview(session clientcore.ID, scope string, force bool) {
	server, _, ok := m.activeServer()
	m.mu.Lock()
	if m.reviewBySession == nil {
		m.reviewBySession = map[string]*mobileReviewState{}
	}
	st := m.reviewBySession[string(session)]
	if st == nil {
		st = &mobileReviewState{expanded: map[string]bool{}}
		m.reviewBySession[string(session)] = st
	}
	if !ok || server == nil {
		st.loading = false
		st.errText = reviewNoServer
		m.mu.Unlock()
		return
	}
	if m.reviewBusy == nil {
		m.reviewBusy = map[string]bool{}
	}
	busy := m.reviewBusy[string(session)]
	if busy || (!force && st.fetched && st.scope == scope) {
		m.mu.Unlock()
		return
	}
	m.reviewBusy[string(session)] = true
	st.loading = true
	st.scope = scope
	st.errText = ""
	m.mu.Unlock()
	go func() {
		changes, err := server.Connection().SessionChanges(context.Background(), session, scope)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.reviewBusy[string(session)] = false
			st := m.reviewBySession[string(session)]
			if st == nil {
				return
			}
			st.loading = false
			st.scope = scope
			if err != nil {
				var apiErr *clientkit.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "snapshots_disabled" {
					st.notGit = true
					st.errText = ""
				} else {
					st.errText = apiDetail(err)
				}
				return
			}
			st.notGit = false
			st.fetched = true
			st.files = make([]clientui.SessionChangeFile, len(changes.Files))
			for i, file := range changes.Files {
				st.files[i] = clientui.SessionChangeFile{
					Path:    file.Path,
					Status:  string(file.Status),
					Added:   int(file.Added),
					Removed: int(file.Removed),
					Binary:  file.Binary,
					Diff:    file.Diff,
				}
			}
		})
	}()
}

// apiDetail is one error's display text: the API error's message, or the
// error itself for the transport failures.
func apiDetail(err error) string {
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Message
	}
	return err.Error()
}

// diffGroup is one file's section of a unified diff.
type diffGroup struct {
	file  string
	lines []string
}

// splitDiffGroups splits a git-style unified diff at its `diff --git`
// headers, keeping each file's hunks together. The group's file is the
// header's post-image path, so added files name themselves.
func splitDiffGroups(diff string) []diffGroup {
	var groups []diffGroup
	current := diffGroup{}
	for _, line := range strings.Split(diff, "\n") {
		if header, ok := diffFileHeader(line); ok {
			if current.file != "" {
				groups = append(groups, current)
			}
			current = diffGroup{file: header}
			continue
		}
		if current.file == "" {
			continue
		}
		if strings.HasPrefix(line, "index ") {
			continue
		}
		current.lines = append(current.lines, line)
	}
	if current.file != "" {
		groups = append(groups, current)
	}
	return groups
}

// diffFileHeader reads one diff header's post-image path, "b/"-stripped.
func diffFileHeader(line string) (string, bool) {
	if !strings.HasPrefix(line, "diff --git ") {
		return "", false
	}
	rest := strings.TrimPrefix(line, "diff --git ")
	parts := strings.Split(rest, " ")
	a, b := parts[0], parts[len(parts)-1]
	file := strings.TrimPrefix(b, "b/")
	if file == "/dev/null" {
		file = strings.TrimPrefix(a, "a/")
	}
	return file, true
}

// groupedDiff renders the staged revert's diff, one file per group, with
// the additions and deletions colored.
func (m *Mobile) groupedDiff(c *ui.Context, diff string) {
	t := c.Theme()
	groups := splitDiffGroups(diff)
	if len(groups) == 0 {
		ui.Text(c, msg(c, "panel.noDiff", nil)).TextColor(t.TextMuted).FontSize(12)
		return
	}
	ui.Scroll(c.Key("changes-diff")).Grow(1).Shrink(1).Children(func() {
		ui.Column(c).Gap(12).Children(func() {
			for gi, group := range groups {
				gi, group := gi, group
				ui.Column(c.Key("diff-group-" + itoa(gi))).Gap(2).Children(func() {
					ui.Text(c, group.file).Bold().FontSize(12)
					for _, line := range group.lines {
						if line == "" {
							continue
						}
						text := ui.Text(c, line).FontSize(11)
						switch {
						case strings.HasPrefix(line, "+"):
							text.TextColor(t.Success)
						case strings.HasPrefix(line, "-"):
							text.TextColor(t.Danger)
						case strings.HasPrefix(line, "@@"):
							text.TextColor(t.Accent)
						default:
							text.TextColor(t.TextMuted)
						}
					}
				})
			}
		})
	})
}
