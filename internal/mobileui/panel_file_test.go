package mobileui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// mobileFileToolsSync builds an idle session turn carrying Read, Write, and
// Edit tool calls so all three filename chips render on one row each.
func mobileFileToolsSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"touch files","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done","status":"complete","created":6,
	     "toolCalls":[
	       {"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","tool":"read","title":"Read tracked.txt",
	        "input":{"path":"src/tracked.txt"},"status":"success","content":[{"type":"text","text":"snippet"}],"durationMs":5},
	       {"toolCallID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc","tool":"write","title":"Write new.txt",
	        "input":{"path":"src/new.txt","content":"abc"},"status":"success","content":[{"type":"text","text":"ok"}],"durationMs":5},
	       {"toolCallID":"call_0192f3a2-7b1c-7d2e-8f3a-123456789abc","tool":"edit","title":"Edit edit.go",
	        "input":{"path":"src/edit.go","oldString":"a","newString":"b"},"status":"success","content":[{"type":"text","text":"ok"}],"durationMs":5}
	     ]}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// Tapping a tool filename chip on mobile (Read / Write / Edit) must open a
// touch-sized file preview tab in the context panel backed by the workspace
// file API's full text, dedupe by workspace path, and clean its state on close
// while remaining restorable from the tab set.
func TestMobileTranscriptFileChipOpensFullFilePanelTab(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, mobileFileToolsSync())
	fake.setSummaries(wireSummaries())

	fullText := "package demo\n" + strings.Repeat("// mobile filler line\n", 60) + "MOBILE_FULL_TAIL_SENTINEL\n"
	fullRaw, err := json.Marshal(map[string]any{"path": "src/tracked.txt", "size": len(fullText), "text": fullText})
	if err != nil {
		t.Fatalf("marshal full file: %v", err)
	}
	fullBody := string(fullRaw)
	var mu sync.Mutex
	pathCalls := map[string]int{}
	fake.setRouteFunc("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content",
		func(w http.ResponseWriter, r *http.Request) {
			rel := r.URL.Query().Get("path")
			mu.Lock()
			pathCalls[rel]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if rel != "src/tracked.txt" {
				_, _ = w.Write([]byte(`{"path":"other","size":5,"text":"other"}`))
				return
			}
			_, _ = w.Write([]byte(fullBody))
		})

	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	m := h.m
	tt := h.tt
	for i := 0; i < 3; i++ {
		tt.Frame()
	}
	for k, p := range m.open {
		if strings.HasPrefix(k, "history:") || strings.HasPrefix(k, "workgroup:") {
			*p = true
		}
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Open src/tracked.txt")
		return ok
	}, "the Read filename chip to mount on mobile")

	for _, label := range []string{"Open src/tracked.txt", "Open src/new.txt", "Open src/edit.go"} {
		chip, ok := tt.AccessByRole(ui.RoleButton, label)
		if !ok {
			t.Fatalf("missing mobile file chip %q: %+v", label, tt.AccessAll())
		}
		if chip.Bounds.H+0.5 < 44 {
			t.Fatalf("chip %q height %.1f below 44-DIP touch floor", label, chip.Bounds.H)
		}
	}

	chip, _ := tt.AccessByRole(ui.RoleButton, "Open src/tracked.txt")
	tt.ClickAt(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)
	auditSettle(tt, auditMotionPrefs)
	mobileCodeLoaded := func(tt *ui.Tester) bool {
		m.mu.Lock()
		tb := m.panelWFiles[mobileWorkspaceFileKey(wireWorkspace, "src/tracked.txt")]
		loaded := tb != nil && tb.loaded && tb.text == fullText && tb.edState != nil && tb.edState.Buffer.String() == fullText
		m.mu.Unlock()
		if !loaded {
			return false
		}
		ed, ok := tt.AccessByRole(ui.RoleTextField, "src/tracked.txt")
		return ok && ed.Bounds.W > 50 && ed.Bounds.H > 50
	}
	awaitMobile(t, tt, mobileCodeLoaded, "the mobile panel to mount the code editor and load the whole workspace file")

	tabKind := clientui.WorkspaceFileTabKind("src/tracked.txt")
	m.mu.Lock()
	if !m.panelOpen || m.panelTab != tabKind || !hasPanelTab(m.panelTabs, tabKind) {
		t.Fatalf("mobile panel open=%v tab=%q tabs=%v, want active %q", m.panelOpen, m.panelTab, m.panelTabs, tabKind)
	}
	stateKey := mobileWorkspaceFileKey(wireWorkspace, "src/tracked.txt")
	tab := m.panelWFiles[stateKey]
	if tab == nil || !tab.loaded || tab.text != fullText {
		t.Fatalf("mobile file tab state = %+v, want loaded full text", tab)
	}
	m.mu.Unlock()
	if countMobilePanelTabs(m.panelTabs, tabKind) != 1 {
		t.Fatalf("duplicate tabs after first click: %v", m.panelTabs)
	}
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 1 || pathCalls["/repo/src/tracked.txt"] != 0 {
		t.Fatalf("unexpected workspace content request paths: %v", pathCalls)
	}
	mu.Unlock()
	for k, p := range m.open {
		if strings.HasPrefix(k, "tool:") && *p {
			t.Errorf("tapping the filename unfolded tool disclosure %q", k)
		}
	}

	refresh, ok := tt.Access("Refresh file")
	if !ok || refresh.Bounds.W+0.5 < 44 || refresh.Bounds.H+0.5 < 44 {
		t.Fatalf("refresh control must meet the 44-DIP touch target: ok=%v bounds=%+v", ok, refresh.Bounds)
	}

	// Reopening by absolute path dedupes to the same tab without refetching.
	m.openWorkspaceFilePreview("/repo/src/tracked.txt")
	auditSettle(tt, auditMotionPrefs)
	if countMobilePanelTabs(m.panelTabs, tabKind) != 1 {
		t.Fatalf("absolute-path reopen added a duplicate tab: %v", m.panelTabs)
	}
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 1 {
		t.Fatalf("dedup reopen refetched the file: %v", pathCalls)
	}
	mu.Unlock()

	// Close drops cached state and records recent-closed; reopening from the
	// remembered tab kind rebuilds and reloads it.
	idx := -1
	for i, k := range m.panelTabs {
		if k == tabKind {
			idx = i
			break
		}
	}
	m.closeMobilePanelTab(idx)
	auditSettle(tt, auditMotionPrefs)
	m.mu.Lock()
	_, stillCached := m.panelWFiles[stateKey]
	m.mu.Unlock()
	if stillCached || hasPanelTab(m.panelTabs, tabKind) {
		t.Fatalf("close left tab or cached state: tabs=%v cached=%v", m.panelTabs, stillCached)
	}

	m.openMobilePanelTab(tabKind)
	auditSettle(tt, auditMotionPrefs)
	awaitMobile(t, tt, mobileCodeLoaded, "reopening the mobile file tab to rebuild its state")
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 2 {
		t.Fatalf("reopen after close should refetch once: %v", pathCalls)
	}
	mu.Unlock()
}

func countMobilePanelTabs(tabs []string, kind string) int {
	n := 0
	for _, k := range tabs {
		if k == kind {
			n++
		}
	}
	return n
}
