package mobileui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// TestMobileComposerChipUsesServerResolvedModelOnUntouchedSession proves an
// open session with an empty session.model shows the server-resolved model and
// level on its chip, not the local catalog's first model.
func TestMobileComposerChipUsesServerResolvedModelOnUntouchedSession(t *testing.T) {
	fake := newWireServer()
	syncBody := strings.Replace(wireSessionSync(), `"model":"openai/gpt-test"`, `"model":""`, 1)
	fake.setSync(wireSession, syncBody)
	fake.setSummaries(wireSummaries())
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/resolved-model",
		200, `{"model":"openai/m-beta#high"}`)

	// Mirror newMobileHarnessWithFake's setup but with routes pre-installed
	// before NewTester renders its first frame.
	h := &mobileHarness{fake: fake}
	cfg := MobileConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Secrets:       newMemorySecrets(),
	}
	m, err := NewMobile(cfg)
	if err != nil {
		t.Fatalf("NewMobile: %v", err)
	}
	h.m = m
	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := m.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	h.server = server
	m.setServerName("wire", "Build box")
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	m.selectServer("wire")
	m.selectSession(wireWorkspace, wireSession)
	awaitSession(t, server)
	h.pull = installTestPullBinder(m)
	h.tt = ui.NewTester(m.view, 390, 844)
	t.Cleanup(func() { m.Close() })

	h.m.mu.Lock()
	h.m.models = mobilePairModels()
	h.m.modelsGeneration++
	h.m.mu.Unlock()

	tt := h.tt
	found := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if h.m.liveModel() == "openai/m-beta#high" {
			for _, info := range tt.AccessAll() {
				if info.Name == "Model: Beta Model · High" {
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !found {
		t.Fatalf("mobile chip did not show server-resolved pair: liveModel = %q, texts = %q", h.m.liveModel(), tt.Texts())
	}
}
