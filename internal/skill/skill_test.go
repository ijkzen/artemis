package skill_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/skill"
	"github.com/ijkzen/artemis/internal/state"
)

func fixture(t *testing.T) (*state.Store, *state.Session) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return store, session
}

func TestActivationIsDurableAndHappensOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := fixture(t)
	manager := skill.New(store, []definition.Skill{{
		ID: "pdf", Name: "PDF", Description: "Read PDFs", Body: "Use pdftotext.", BaseDir: "/skills/pdf",
	}})

	first, err := manager.Activate(ctx, session.ID, "pdf")
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if first.AlreadyActive {
		t.Error("first activation reports already active")
	}
	if first.Skill.Body != "Use pdftotext." || first.Skill.BaseDir != "/skills/pdf" {
		t.Errorf("activation = %+v, want the skill body and base directory", first)
	}
	active, err := store.ListSessionSkills(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills: %v", err)
	}
	if len(active) != 1 || active[0].SkillID != "pdf" {
		t.Fatalf("active = %+v, want one pdf activation", active)
	}

	second, err := manager.Activate(ctx, session.ID, "pdf")
	if err != nil {
		t.Fatalf("second Activate: %v", err)
	}
	if !second.AlreadyActive {
		t.Error("second activation did not report already active")
	}
	active, err = store.ListSessionSkills(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills: %v", err)
	}
	if len(active) != 1 {
		t.Errorf("active = %+v, want the activation recorded once", active)
	}
}

func TestUnknownSkillIsAnError(t *testing.T) {
	t.Parallel()

	store, session := fixture(t)
	manager := skill.New(store, nil)
	if _, err := manager.Activate(context.Background(), session.ID, "missing"); !errors.Is(err, skill.ErrUnknownSkill) {
		t.Fatalf("error = %v, want ErrUnknownSkill", err)
	}
}

func TestActivationWithoutAStoreFailsClosed(t *testing.T) {
	t.Parallel()

	manager := skill.New(nil, []definition.Skill{{ID: "pdf", Body: "body"}})
	if _, err := manager.Activate(context.Background(), "ses_1", "pdf"); !errors.Is(err, skill.ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
}
