package contextsnapshot_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/contextsnapshot"
)

// pairResolver mimics catalog.Resolve's first-non-empty slot order over the
// inputs the context snapshot passes, recording the exact ModelRequest.
func pairResolver(captured *contextsnapshot.ModelRequest) func(context.Context, contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
	return func(_ context.Context, req contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
		*captured = req
		chosen := req.Override
		if chosen == "" {
			chosen = req.AgentModel
		}
		if chosen == "" {
			chosen = req.SessionModel
		}
		if chosen == "" {
			chosen = req.DefaultModel
		}
		return contextsnapshot.ModelSelection{Model: chosen}, nil
	}
}

// TestUnpickedSessionUsesAgentDefaultPairAndIgnoresLaterProjectPick protects
// historical-session stability: a session that never manually chose a model
// runs its agent's fused default pair (model + #thoughtLevel), and setting a
// project last-manual pair afterwards does not rewrite that session's choice.
func TestUnpickedSessionUsesAgentDefaultPairAndIgnoresLaterProjectPick(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"),
		`{"model":"local/cfg-model","agents":{"build":{"model":"local/agent-model","thoughtLevel":"high"}}}`)

	var gotReq contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store: f.store, Config: f.config, Home: f.home, ConfigHome: f.configHome,
		ModelResolver: pairResolver(&gotReq),
	})

	snap, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if snap.Model != "local/agent-model#high" || gotReq.AgentModel != "local/agent-model#high" {
		t.Fatalf("default pair = model %q agentModel %q, want local/agent-model#high", snap.Model, gotReq.AgentModel)
	}

	// A project manual pair recorded after this session exists must not reach
	// the untouched historical session's resolution.
	if _, err := f.store.SetWorkspaceModel(context.Background(), f.workspace.ID, "local/project-last#low"); err != nil {
		t.Fatalf("SetWorkspaceModel: %v", err)
	}
	snap, err = manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve after workspace model: %v", err)
	}
	if snap.Model != "local/agent-model#high" || gotReq.Override != "" {
		t.Errorf("historical unpicked session moved to %q (override %q), want agent default pair", snap.Model, gotReq.Override)
	}
}

// TestManualSessionPairWinsAsOneUnit protects manual selection precedence and
// pair coupling: session.model beats the profile's default model AND its
// thoughtLevel is never layered on, even when the session picks the same base
// model at its default variant (bare reference, no #level).
func TestManualSessionPairWinsAsOneUnit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"),
		`{"model":"local/cfg-model","agents":{"build":{"model":"local/agent-model","thoughtLevel":"high"}}}`)

	var gotReq contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store: f.store, Config: f.config, Home: f.home, ConfigHome: f.configHome,
		ModelResolver: pairResolver(&gotReq),
	})

	// Different model, explicit level: manual pair wins with its own #low.
	if _, err := f.store.SetSessionModel(context.Background(), f.session.ID, "local/manual-model#low"); err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}
	snap, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if snap.Model != "local/manual-model#low" {
		t.Errorf("manual pair resolved to %q, want local/manual-model#low (not agent default)", snap.Model)
	}

	// Same base model, no level picked: session's default variant stands and
	// the profile's thoughtLevel "high" is NOT mixed in.
	if _, err := f.store.SetSessionModel(context.Background(), f.session.ID, "local/agent-model"); err != nil {
		t.Fatalf("SetSessionModel bare: %v", err)
	}
	snap, err = manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve bare: %v", err)
	}
	if snap.Model != "local/agent-model" || gotReq.Override != "local/agent-model" {
		t.Errorf("bare manual pick resolved to %q (override %q), want local/agent-model without profile thoughtLevel", snap.Model, gotReq.Override)
	}
}

// TestOrphanThoughtLevelNeverLeavesTheModel proves that even a hand-written
// config with thoughtLevel but no model cannot emit a level on its own or
// override the config default model's variant.
func TestOrphanThoughtLevelNeverLeavesTheModel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"),
		`{"model":"local/cfg-model#low","agents":{"build":{"thoughtLevel":"high"}}}`)

	var gotReq contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store: f.store, Config: f.config, Home: f.home, ConfigHome: f.configHome,
		ModelResolver: pairResolver(&gotReq),
	})
	snap, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if gotReq.AgentModel != "" || snap.Model != "local/cfg-model#low" {
		t.Errorf("orphan thoughtLevel leaked: agentModel = %q, model = %q, want config default pair", gotReq.AgentModel, snap.Model)
	}
}

// TestHighestDefaultEffortFlagScopedToNonAux protects the boundary of the
// max-effort default: ordinary turns carry HighestDefaultEffort so a pure
// catalog fallback can pick the max level, while auxiliary profiles (title)
// never do. EffectiveModel uses the same request pipeline.
func TestHighestDefaultEffortFlagScopedToNonAux(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(t, filepath.Join(f.configHome, "artemis.json"), `{}`)
	var lastReq contextsnapshot.ModelRequest
	manager := contextsnapshot.New(contextsnapshot.Options{
		Store: f.store, Config: f.config, Home: f.home, ConfigHome: f.configHome,
		ModelResolver: func(_ context.Context, req contextsnapshot.ModelRequest) (contextsnapshot.ModelSelection, error) {
			lastReq = req
			return contextsnapshot.ModelSelection{Model: "resolved/pair#max"}, nil
		},
	})

	if _, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	}); err != nil {
		t.Fatalf("Resolve turn: %v", err)
	}
	if !lastReq.HighestDefaultEffort {
		t.Errorf("ordinary turn HighestDefaultEffort = false, want true")
	}

	if _, err := manager.Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID, AgentID: "title",
	}); err != nil {
		t.Fatalf("Resolve title: %v", err)
	}
	if lastReq.HighestDefaultEffort {
		t.Errorf("auxiliary title resolution HighestDefaultEffort = true, want false")
	}

	model, err := manager.EffectiveModel(context.Background(), "", f.workspace.ID, "build")
	if err != nil || model != "resolved/pair#max" || !lastReq.HighestDefaultEffort {
		t.Errorf("EffectiveModel = %q err=%v req=%+v, want resolver pair with HighestDefaultEffort true", model, err, lastReq)
	}
}
