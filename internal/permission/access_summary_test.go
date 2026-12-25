package permission_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
)

// TestAccessSummaryClassifiesVisibleTools protects the per-tool access summary
// shown in the settings tool list: allow for ordinary allowed tools, ask for
// default-ask actions, and partial when general resources are denied while
// narrower resources allow (Plan's edit tools) or narrow denies carve out of
// an allow. Tools hidden by WhollyDenied are filtered upstream.
func TestAccessSummaryClassifiesVisibleTools(t *testing.T) {
	t.Parallel()

	base := permission.NewEvaluator(permission.Config{})
	if got := base.AccessSummary(permission.ActionEdit); got != "allow" {
		t.Errorf("default edit summary = %q, want allow", got)
	}
	if got := base.AccessSummary(permission.ActionAutomationCreate); got != "ask" {
		t.Errorf("default automation create summary = %q, want ask", got)
	}
	if got := base.AccessSummary(permission.ActionRead); got != "allow" {
		t.Errorf("default read summary = %q, want allow (env asks are narrower asks, not star denies)", got)
	}

	planRules := []permission.Rule{
		{Action: permission.ActionQuestion, Resource: "*", Effect: permission.Allow, Layer: permission.LayerAgent},
		{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		{Action: permission.ActionEdit, Resource: "/plans/*", Effect: permission.Allow, Layer: permission.LayerAgent},
	}
	planEval := permission.NewEvaluator(permission.Config{Agent: planRules})
	if planEval.WhollyDenied(permission.ActionEdit) {
		t.Fatal("plan edit must not be wholly denied when a narrower allow exists")
	}
	if got := planEval.AccessSummary(permission.ActionEdit); got != "partial" {
		t.Errorf("plan edit summary = %q, want partial", got)
	}
	if got := planEval.AccessSummary(permission.ActionShell); got != "allow" {
		t.Errorf("plan shell summary = %q, want allow", got)
	}
	if got := planEval.AccessSummary(permission.ActionQuestion); got != "allow" {
		t.Errorf("plan question summary = %q, want allow", got)
	}

	narrowDeny := permission.NewEvaluator(permission.Config{Agent: []permission.Rule{
		{Action: permission.ActionRead, Resource: "secrets/*", Effect: permission.Deny, Layer: permission.LayerAgent},
	}})
	if got := narrowDeny.AccessSummary(permission.ActionRead); got != "partial" {
		t.Errorf("read with narrow deny summary = %q, want partial", got)
	}

	denied := permission.NewEvaluator(permission.Config{Agent: []permission.Rule{
		{Action: permission.ActionAll, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
	}})
	if !denied.WhollyDenied(permission.ActionShell) {
		t.Errorf("blanket agent deny should wholly deny shell")
	}
}
