//go:build unix

package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// sseWireFrame holds one raw SSE data payload and its decoded envelope.
type sseWireFrame struct {
	raw      map[string]any
	envelope protocol.EventEnvelope
}

func openSSEStream(ctx context.Context, t *testing.T, client *http.Client, url, token string) <-chan sseWireFrame {
	t.Helper()
	out := make(chan sseWireFrame, 512)
	go func() {
		defer close(out)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return
		}
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		var dataLines []string
		flush := func() bool {
			if len(dataLines) == 0 {
				return true
			}
			raw := strings.Join(dataLines, "\n")
			dataLines = nil
			var obj map[string]any
			if err := json.Unmarshal([]byte(raw), &obj); err != nil {
				return false
			}
			var env protocol.EventEnvelope
			if err := json.Unmarshal([]byte(raw), &env); err != nil {
				return false
			}
			select {
			case out <- sseWireFrame{raw: obj, envelope: env}:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for scanner.Scan() {
			line := strings.TrimRight(scanner.Text(), "\r")
			if line == "" {
				if !flush() {
					return
				}
				continue
			}
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		_ = flush()
	}()
	return out
}

func drainSSEUntil(ctx context.Context, t *testing.T, ch <-chan sseWireFrame, match func(sseWireFrame) bool) []sseWireFrame {
	t.Helper()
	var frames []sseWireFrame
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				t.Fatal("SSE stream closed before expected frame")
			}
			frames = append(frames, f)
			if match(f) {
				return frames
			}
		case <-time.After(20 * time.Second):
			t.Fatal("timed out reading SSE frames")
		case <-ctx.Done():
			t.Fatalf("SSE context ended: %v", ctx.Err())
		}
	}
}

// Invariant: session.tool.progress travels over real HTTP SSE as a transient
// envelope (no durable meta), arrives after called and before its single
// terminal fact, is never persisted or replayed, and reconnecting followers
// receive no fabricated historical progress.
func TestToolProgressSSEIsTransientOrderedAndNeverReplayed(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	model := fake.New(
		fake.Step{
			ToolCalls: []provider.ToolCall{
				{ID: "prov-s1", Name: "shell", Input: `{"command":"printf first"}`},
				{ID: "prov-s2", Name: "shell", Input: `{"command":"printf second"}`},
			},
			Finish: "tool_calls",
		},
		fake.Step{Deltas: []string{"shell done"}},
	)
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:    t.TempDir(),
		ConfigHome:  t.TempDir(),
		Logger:      quietLogger(),
		Agent:       agent.Options{Provider: model},
		Permissions: shellAllowed(),
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })

	ts := httptest.NewServer(d.Handler())
	t.Cleanup(ts.Close)

	token := d.LocalToken()
	httpClient := ts.Client()
	sdkClient, err := sdk.NewClient(sdk.Config{
		Endpoint:  ts.URL,
		Transport: httpClient.Transport,
		Token:     sdk.StaticToken(token),
	})
	if err != nil {
		t.Fatalf("sdk.NewClient: %v", err)
	}
	if err := sdkClient.Connect(ctx); err != nil {
		t.Fatalf("sdk Connect: %v", err)
	}
	t.Cleanup(func() { _ = sdkClient.Close() })

	workspaceDir := t.TempDir()
	workspace, err := sdkClient.CreateWorkspace(ctx, workspaceDir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := sdkClient.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "SSE progress"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	syncState, err := sdkClient.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}

	baseLogURL := fmt.Sprintf("%s/api/v1/sessions/%s/log", ts.URL, session.ID)
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	live := openSSEStream(streamCtx, t, httpClient,
		baseLogURL+"?after="+strconv.FormatInt(syncState.Watermark, 10)+"&follow=true", token)
	drainSSEUntil(streamCtx, t, live, func(f sseWireFrame) bool { return f.envelope.Type == protocol.EventLogSynced })

	if _, err := sdkClient.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run two shells"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	liveFrames := drainSSEUntil(streamCtx, t, live, func(f sseWireFrame) bool {
		return f.envelope.Type == protocol.EventExecutionSucceeded
	})

	progressCount := 0
	calledIDs := map[string]bool{}
	terminalIDs := map[string]int{}
	lastProgressIdx := map[string]int{}
	calledIdx := map[string]int{}
	terminalIdx := map[string]int{}

	for i, f := range liveFrames {
		if f.envelope.Type != protocol.EventToolProgress {
			continue
		}
		progressCount++
		if _, hasDurable := f.raw["durable"]; hasDurable {
			t.Errorf("transient progress envelope carries durable field: %s", progressFrameJSON(f.raw))
		}
		if f.envelope.Durable.IsSet() {
			t.Error("decoded progress envelope has Durable meta set")
		}
		if sid, ok := f.envelope.SessionID.Get(); !ok || sid != session.ID {
			t.Errorf("progress sessionID = %v", f.envelope.SessionID)
		}
		data, err := protocol.DecodeEventData(f.envelope.Type, protocol.EventVersion1, f.envelope.Data)
		if err != nil {
			t.Fatalf("DecodeEventData progress: %v", err)
		}
		p, ok := data.(*protocol.ToolProgressData)
		if !ok || p.ToolCallID == "" || p.Tool != "shell" || p.MessageID == "" || p.Phase != "status" {
			t.Fatalf("unexpected ToolProgressData: %+v", data)
		}
		if len(p.Metadata) == 0 || !bytes.Contains(p.Metadata, []byte(`"shellID"`)) || !bytes.Contains(p.Metadata, []byte(`"status":"running"`)) {
			t.Errorf("progress metadata missing shellID/running: %s", p.Metadata)
		}
		if lastProgressIdx[p.ToolCallID] > 0 && calledIdx[p.ToolCallID] == 0 {
			t.Errorf("progress for %s arrived before called", p.ToolCallID)
		}
		lastProgressIdx[p.ToolCallID] = i
	}

	// Index called and terminal positions per toolCallID to assert exact order.
	for i, f := range liveFrames {
		switch f.envelope.Type {
		case protocol.EventToolCalled:
			var c protocol.ToolCalledData
			if err := json.Unmarshal(f.envelope.Data, &c); err == nil {
				calledIDs[c.ToolCallID] = true
				calledIdx[c.ToolCallID] = i
			}
		case protocol.EventToolSuccess, protocol.EventToolFailed:
			var s struct {
				ToolCallID string `json:"toolCallID"`
			}
			if err := json.Unmarshal(f.envelope.Data, &s); err == nil {
				terminalIDs[s.ToolCallID]++
				terminalIdx[s.ToolCallID] = i
			}
		}
	}
	if progressCount < 2 {
		t.Fatalf("live progress frames = %d, want at least one per shell call (2)", progressCount)
	}
	if len(calledIDs) != 2 {
		t.Fatalf("tool.called count = %d, want 2", len(calledIDs))
	}
	for id := range calledIDs {
		if terminalIDs[id] != 1 {
			t.Errorf("call %s terminals = %d, want exactly 1", id, terminalIDs[id])
		}
		if calledIdx[id] >= lastProgressIdx[id] || lastProgressIdx[id] >= terminalIdx[id] {
			t.Errorf("call %s order violated: called=%d progressLast=%d terminal=%d",
				id, calledIdx[id], lastProgressIdx[id], terminalIdx[id])
		}
	}

	// Non-follow log replay must contain zero progress events and report a
	// watermark that progress never advanced.
	replay := openSSEStream(ctx, t, httpClient, baseLogURL+"?after=0", token)
	replayed := drainSSEUntil(ctx, t, replay, func(f sseWireFrame) bool {
		return f.envelope.Type == protocol.EventLogSynced
	})
	var endWatermark int64
	for _, f := range replayed {
		switch f.envelope.Type {
		case protocol.EventToolProgress:
			t.Error("replayed durable log contained session.tool.progress")
		case protocol.EventLogSynced:
			var ls protocol.LogSyncedData
			if err := json.Unmarshal(f.envelope.Data, &ls); err != nil {
				t.Fatal(err)
			}
			endWatermark = ls.Watermark
		}
	}
	if endWatermark <= syncState.Watermark {
		t.Errorf("log.synced watermark = %d, want > initial %d", endWatermark, syncState.Watermark)
	}

	// A reconnecting follower starting at the current watermark sees only
	// log.synced and no historical or fabricated tool progress.
	reconnectCtx, stopReconnect := context.WithCancel(ctx)
	defer stopReconnect()
	reconnect := openSSEStream(reconnectCtx, t, httpClient,
		baseLogURL+"?after="+strconv.FormatInt(endWatermark, 10)+"&follow=true", token)
	connectedFrames := drainSSEUntil(reconnectCtx, t, reconnect, func(f sseWireFrame) bool {
		return f.envelope.Type == protocol.EventLogSynced
	})
	if len(connectedFrames) != 1 {
		t.Errorf("reconnect catch-up frames = %d, want only log.synced at current watermark", len(connectedFrames))
	}
	select {
	case extra := <-reconnect:
		t.Errorf("reconnect stream delivered unexpected frame: %s (%s)", extra.envelope.Type, progressFrameJSON(extra.raw))
	case <-time.After(200 * time.Millisecond):
		// Quiet is correct: no history progress fabricated on reconnect.
	}
}

func progressFrameJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
