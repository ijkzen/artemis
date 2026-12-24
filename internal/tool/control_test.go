package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/internal/tool"
)

type controlPlanTool struct {
	name    string
	checks  []permission.Check
	run     func(ctx context.Context) (*tool.Result, error)
	runHits *int
}

func (t *controlPlanTool) Name() string                 { return t.name }
func (t *controlPlanTool) Description() string          { return "control mapping test tool" }
func (t *controlPlanTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *controlPlanTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{
		Checks: t.checks,
		Run: func(ctx context.Context) (*tool.Result, error) {
			if t.runHits != nil {
				*t.runHits++
			}
			if t.run != nil {
				return t.run(ctx)
			}
			return &tool.Result{}, nil
		},
	}, nil
}

// Invariant: gate outcomes split like OpenCode V2. Bare user reject is the
// only permission outcome carrying ErrControlInterrupt; feedback reject
// (CorrectedError), rule/policy/hook denials (BlockedError), and gate
// cancellation remain ordinary terminal failures without Control.
func TestAuthorizationFailureV2TypeMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		err        error
		wantType   string
		wantCtrl   bool
		wantSubstr string
	}{
		{
			name:       "bare user reject is control interrupt",
			err:        &permission.RejectedError{},
			wantType:   "aborted",
			wantCtrl:   true,
			wantSubstr: "rejected",
		},
		{
			name:       "reject with feedback is CorrectedError model feedback",
			err:        &permission.RejectedError{Message: "use the staging branch"},
			wantType:   "permission_rejected",
			wantSubstr: "use the staging branch",
		},
		{
			name:       "rule deny is BlockedError model feedback",
			err:        permission.ErrDeniedByRule,
			wantType:   "permission_denied",
			wantSubstr: "permission rule",
		},
		{
			name:       "policy deny is model feedback",
			err:        permission.ErrPolicyDenied,
			wantType:   "policy_denied",
			wantSubstr: "configuration policy",
		},
		{
			name:       "hook deny is model feedback",
			err:        &permission.HookDeniedError{Message: "denied by hook"},
			wantType:   "permission_denied",
			wantSubstr: "denied by hook",
		},
		{
			name:     "gate cancellation is aborted but not control decline",
			err:      permission.ErrCancelled,
			wantType: "aborted",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runHits := 0
			gate := &fakeGate{err: tc.err}
			runtime := tool.NewRuntime(tool.Options{
				Gate: gate,
				Tools: []tool.Tool{&controlPlanTool{
					name:    "guarded",
					checks:  []permission.Check{{Action: "guarded", Resource: "*"}},
					runHits: &runHits,
				}},
			})
			_, failure := runtime.Execute(context.Background(), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"},
				tool.Call{ID: "call_1", Name: "guarded", Input: json.RawMessage(`{}`)})
			if failure == nil || failure.Type != tc.wantType {
				t.Fatalf("failure = %+v, want type %s", failure, tc.wantType)
			}
			if got := errors.Is(failure.Control, tool.ErrControlInterrupt); got != tc.wantCtrl {
				t.Errorf("Control = %v, want errors.Is(ErrControlInterrupt)=%v", failure.Control, tc.wantCtrl)
			}
			if !strings.Contains(failure.Message, tc.wantSubstr) {
				t.Errorf("message = %q, want substring %q", failure.Message, tc.wantSubstr)
			}
			if runHits != 0 {
				t.Errorf("Run executed %d times on denied call, want 0", runHits)
			}
		})
	}
}

// Invariant: a bare question dismissal is a control interrupt; a dismissal
// with a note and an ordinary tool.Error stay model-facing without Control.
func TestQuestionDismissalAndToolErrorV2Mapping(t *testing.T) {
	t.Parallel()

	t.Run("bare dismissal interrupts", func(t *testing.T) {
		t.Parallel()
		runtime := tool.NewRuntime(tool.Options{
			Gate:      &fakeGate{},
			Questions: &fakeQuestionAsker{err: &question.DismissedError{}},
		})
		_, failure := runtime.Execute(context.Background(), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"},
			tool.Call{ID: "call_q", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions()))})
		if failure == nil || failure.Type != "aborted" || !errors.Is(failure.Control, tool.ErrControlInterrupt) {
			t.Fatalf("bare dismissal failure = %+v, want aborted with ErrControlInterrupt", failure)
		}
	})

	t.Run("noted dismissal continues", func(t *testing.T) {
		t.Parallel()
		runtime := tool.NewRuntime(tool.Options{
			Gate:      &fakeGate{},
			Questions: &fakeQuestionAsker{err: &question.DismissedError{Message: "not now"}},
		})
		_, failure := runtime.Execute(context.Background(), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"},
			tool.Call{ID: "call_q", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions()))})
		if failure == nil || failure.Type != "question_dismissed" || failure.Control != nil {
			t.Fatalf("noted dismissal failure = %+v, want model-facing question_dismissed", failure)
		}
	})

	t.Run("ordinary tool error continues", func(t *testing.T) {
		t.Parallel()
		runtime := tool.NewRuntime(tool.Options{
			Gate: &fakeGate{},
			Tools: []tool.Tool{&controlPlanTool{
				name: "broken",
				run: func(context.Context) (*tool.Result, error) {
					return nil, &tool.Error{Type: "read_failed", Message: "disk error"}
				},
			}},
		})
		_, failure := runtime.Execute(context.Background(), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"},
			tool.Call{ID: "call_b", Name: "broken", Input: json.RawMessage(`{}`)})
		if failure == nil || failure.Type != "read_failed" || failure.Control != nil {
			t.Fatalf("tool.Error failure = %+v, want model-facing read_failed", failure)
		}
	})
}
