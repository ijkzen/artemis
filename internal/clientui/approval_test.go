package clientui_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// The option list is the reference's sorted contract: allow once, always
// allow, deny — in that order, with Always disabled exactly when the server
// would refuse it and never for a patternless resource, which the server
// tolerates since the OpenCode alignment.
func TestApprovalOptionsKeepTheReferenceOrder(t *testing.T) {
	t.Parallel()

	request := protocol.PermissionRequest{ID: "per_1"}
	options := clientui.ApprovalOptions(nil, request)
	if len(options) != 3 {
		t.Fatalf("the ask offers %d options, want 3", len(options))
	}
	if options[0].LabelKey != "approval.option.allow" || options[0].DescriptionKey != "approval.option.allowOnce" {
		t.Errorf("the first option is %s/%s, want allow/allowOnce", options[0].LabelKey, options[0].DescriptionKey)
	}
	if options[1].LabelKey != "approval.option.always" || options[1].DescriptionKey != "approval.option.alwaysGeneric" {
		t.Errorf("the second option is %s/%s, want always/alwaysGeneric", options[1].LabelKey, options[1].DescriptionKey)
	}
	if options[2].LabelKey != "approval.option.deny" || options[2].DescriptionKey != "approval.option.denyOnce" {
		t.Errorf("the third option is %s/%s, want deny/denyOnce", options[2].LabelKey, options[2].DescriptionKey)
	}
	if options[0].Decision != clientcore.DecisionOnce || options[1].Decision != clientcore.DecisionAlways || options[2].Decision != clientcore.DecisionReject {
		t.Errorf("the decisions are %v/%v/%v, want once/always/reject",
			options[0].Decision, options[1].Decision, options[2].Decision)
	}
	if options[1].DisabledKey != "" {
		t.Errorf("a plain ask's Always is disabled with %q, want available", options[1].DisabledKey)
	}
}

// A resource without a deterministic pattern must not disable Always: the
// server accepts the reply and lets the patternless resource contribute
// nothing, so the UI is stricter than the server if it does.
func TestApprovalOptionsAlwaysSurvivesAMissingPattern(t *testing.T) {
	t.Parallel()

	request := protocol.PermissionRequest{
		ID: "per_1",
		Resources: []protocol.PermissionResource{
			{Action: "shell", Resource: "go test ./...", Effect: "ask"},
		},
	}
	options := clientui.ApprovalOptions(nil, request)
	if options[1].DisabledKey != "" {
		t.Errorf("a patternless ask disabled Always with %q, want available", options[1].DisabledKey)
	}
	if options[1].DescriptionKey != "approval.option.alwaysCommand" {
		t.Errorf("a shell ask's scope is %q, want alwaysCommand", options[1].DescriptionKey)
	}
}

// A required ask cannot save Always, and neither can one the server
// already refused; the disabled row names which.
func TestApprovalOptionsAlwaysDisablesOnRequiredAndRefused(t *testing.T) {
	t.Parallel()

	required := protocol.PermissionRequest{ID: "per_1", Required: true}
	if got := clientui.ApprovalOptions(nil, required)[1].DisabledKey; got != "approval.option.alwaysRequired" {
		t.Errorf("a required ask's Always reason is %q, want alwaysRequired", got)
	}

	proj := clientcore.SessionProjection{AlwaysUnavailable: map[protocol.ID]struct{}{"per_1": {}}}
	refused := protocol.PermissionRequest{ID: "per_1"}
	if got := clientui.ApprovalOptions(&proj, refused)[1].DisabledKey; got != "approval.option.alwaysRefused" {
		t.Errorf("a refused ask's Always reason is %q, want alwaysRefused", got)
	}
}

// The Always scope follows the ask's resources: shell asks cover the same
// command, path asks the same file operation, anything else the same
// request shape.
func TestApprovalOptionsScopeFollowsTheResources(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		action   string
		resource protocol.PermissionResource
		want     string
	}{
		{"a read ask covers the file", "read", protocol.PermissionResource{Action: "read"}, "approval.option.alwaysFile"},
		{"an edit ask covers the file", "edit", protocol.PermissionResource{Action: "edit"}, "approval.option.alwaysFile"},
		{"a write ask covers the file", "write", protocol.PermissionResource{Action: "write"}, "approval.option.alwaysFile"},
		{"an MCP ask covers the request", "mcp", protocol.PermissionResource{Action: "search_docs"}, "approval.option.alwaysGeneric"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request := protocol.PermissionRequest{ID: "per_1", Action: tc.action, Resources: []protocol.PermissionResource{tc.resource}}
			if got := clientui.ApprovalOptions(nil, request)[1].DescriptionKey; got != tc.want {
				t.Errorf("the %s ask's scope is %q, want %q", tc.action, got, tc.want)
			}
		})
	}
}

// The rule chips show at most five ":*" shell prefixes with the suffix
// stripped; exact patterns stay unshown, as the reference keeps them.
func TestApprovalOptionsPrefixChipsCapAtFive(t *testing.T) {
	t.Parallel()

	request := protocol.PermissionRequest{
		ID: "per_1",
		Resources: []protocol.PermissionResource{
			{Action: "shell", Resource: "cmd one", Patterns: []string{"go test:*", "go vet:*"}},
			{Action: "shell", Resource: "cmd two", Patterns: []string{"/exact/command", "make:*", "git:*", "go build:*", "go run:*", "go mod:*"}},
		},
	}
	options := clientui.ApprovalOptions(nil, request)
	scopes := options[1].Scopes
	if len(scopes) != 5 {
		t.Fatalf("the chips carry %d prefixes, want 5", len(scopes))
	}
	want := []string{"go test", "go vet", "make", "git", "go build"}
	for i, prefix := range want {
		if scopes[i] != prefix {
			t.Errorf("chip %d is %q, want %q", i, scopes[i], prefix)
		}
	}
}

// A file-scope ask never shows command chips even when its patterns carry
// wildcards: the chips are the shell prefixes alone.
func TestApprovalOptionsChipsSkipNonShellPatterns(t *testing.T) {
	t.Parallel()

	request := protocol.PermissionRequest{
		ID: "per_1",
		Resources: []protocol.PermissionResource{
			{Action: "read", Resource: "/tmp/outside", Patterns: []string{"/tmp/*"}},
		},
	}
	options := clientui.ApprovalOptions(nil, request)
	if len(options[1].Scopes) != 0 {
		t.Errorf("a read ask shows %d chips, want none", len(options[1].Scopes))
	}
	if options[1].DescriptionKey != "approval.option.alwaysFile" {
		t.Errorf("the read scope is %q, want alwaysFile", options[1].DescriptionKey)
	}
}

// An embedded card renders no chrome of its own — no surface, border,
// radius, or padding — because a sheet never nests a card inside itself
// (DESIGN.md LAY-04): the host sheet supplies the surface and the insets.
// The standalone dock card keeps its padding.
func TestApprovalCardEmbeddedDropsChrome(t *testing.T) {
	t.Parallel()

	request := protocol.PermissionRequest{ID: "per_1"}
	options := clientui.ApprovalOptions(nil, request)
	titleX := func(embedded bool) float32 {
		sel, feedback := 0, ""
		tt := ui.NewTesterWith(func(c *ui.Context) {
			ui.Box(c).Fill().Background(ui.RGB(7, 7, 7))
			clientui.ApprovalCard(c, request, options, clientui.ApprovalCardOptions{
				Density:          clientui.DensityComfortable,
				Embedded:         embedded,
				Selected:         &sel,
				Feedback:         &feedback,
				OnSubmit:         func(int) {},
				OnSubmitFeedback: func(string) {},
			})
		}, 400, 800, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
		tt.Frame()
		title, ok := tt.AccessByRole(ui.RoleText, "Permission required")
		if !ok {
			t.Fatalf("embedded=%v: the card's title is missing", embedded)
		}
		return title.Bounds.X
	}
	if x := titleX(true); x != 0 {
		t.Errorf("the embedded card kept an inset (title x %v, want 0): the sheet owns the padding", x)
	}
	if x := titleX(false); x < clientui.ApprovalCardPadding {
		t.Errorf("the standalone card lost its padding (title x %v, want at least %v)", x, clientui.ApprovalCardPadding)
	}
}
