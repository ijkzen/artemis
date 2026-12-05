package tool_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// fakeSkillStore is an in-memory tool.SkillStore.
type fakeSkillStore struct {
	skills      map[string]tool.SkillInfo
	activations []string
	active      map[string]bool
	bodies      map[string]*tool.SkillActivation
}

func newFakeSkillStore() *fakeSkillStore {
	return &fakeSkillStore{
		skills: map[string]tool.SkillInfo{
			"pdf": {ID: "pdf", Name: "PDF tools", Description: "Read PDFs"},
		},
		active: map[string]bool{},
		bodies: map[string]*tool.SkillActivation{
			"pdf": {
				ID: "pdf", Name: "PDF tools", Body: "Use pdftotext to extract text.",
				BaseDir: "/skills/pdf", Paths: []string{"scripts/extract.sh"},
			},
		},
	}
}

func (s *fakeSkillStore) Lookup(id string) (tool.SkillInfo, bool) {
	skill, ok := s.skills[id]
	return skill, ok
}

func (s *fakeSkillStore) Activate(_ context.Context, sessionID, id string) (*tool.SkillActivation, error) {
	s.activations = append(s.activations, sessionID+":"+id)
	activation := *s.bodies[id]
	activation.AlreadyActive = s.active[id]
	s.active[id] = true
	return &activation, nil
}

func skillEnv(t *testing.T, store tool.SkillStore) *tool.Env {
	t.Helper()
	env, _ := newEnv(t)
	env.Skills = store
	return env
}

func executeSkill(t *testing.T, env *tool.Env, input string) (*tool.Result, *tool.Failure) {
	t.Helper()
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	return runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "skill", Input: json.RawMessage(input),
	})
}

func TestSkillToolActivatesAndInjectsBodyOnce(t *testing.T) {
	t.Parallel()

	store := newFakeSkillStore()
	env := skillEnv(t, store)
	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "skill", Input: json.RawMessage(`{"name":"pdf"}`),
	})
	if failure != nil {
		t.Fatalf("skill failure = %+v", failure)
	}
	text := skillResultText(result)
	for _, want := range []string{"PDF tools", "/skills/pdf", "scripts/extract.sh", "Use pdftotext to extract text."} {
		if !strings.Contains(text, want) {
			t.Errorf("result = %q, want %q", text, want)
		}
	}
	if len(gate.requests) != 1 {
		t.Fatalf("gate requests = %d, want one", len(gate.requests))
	}
	check := gate.requests[0].Checks[0]
	if check.Action != permission.ActionSkill || check.Resource != "pdf" {
		t.Errorf("check = %+v, want a skill check for pdf", check)
	}
	if len(store.activations) != 1 || store.activations[0] != "ses_1:pdf" {
		t.Errorf("activations = %v, want one for the session", store.activations)
	}

	second, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_2", Name: "skill", Input: json.RawMessage(`{"name":"pdf"}`),
	})
	if failure != nil {
		t.Fatalf("second skill failure = %+v", failure)
	}
	secondText := skillResultText(second)
	if strings.Contains(secondText, "Use pdftotext") {
		t.Errorf("second result = %q, want the body repeated only once", secondText)
	}
	if !strings.Contains(secondText, "already active") {
		t.Errorf("second result = %q, want an already-active notice", secondText)
	}
}

func skillResultText(result *tool.Result) string {
	var text strings.Builder
	for _, part := range result.Content {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func TestSkillToolRejectsUnknownSkills(t *testing.T) {
	t.Parallel()

	_, failure := executeSkill(t, skillEnv(t, newFakeSkillStore()), `{"name":"missing"}`)
	if failure == nil || failure.Type != "unknown_skill" {
		t.Fatalf("failure = %+v, want unknown_skill", failure)
	}
}

func TestSkillToolFailsClosedWithoutACatalog(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	_, failure := executeSkill(t, env, `{"name":"pdf"}`)
	if failure == nil || failure.Type != "skill_unavailable" {
		t.Fatalf("failure = %+v, want skill_unavailable", failure)
	}
}

func TestSkillToolInputValidation(t *testing.T) {
	t.Parallel()

	env := skillEnv(t, newFakeSkillStore())
	for _, input := range []string{
		`{}`,
		`{"name":""}`,
		`{"name":"pdf","extra":1}`,
		`not json`,
	} {
		_, failure := executeSkill(t, env, input)
		if failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("input %q failure = %+v, want invalid_tool_input", input, failure)
		}
	}
}
