package clientkit_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// The command definition endpoints the Commands settings page drives: the
// resolved listing and the user command file's create, update, enable, and
// delete.

func TestConnectionCommandDefinitionsReadsTheListing(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/command-definitions", http.StatusOK, `{"items":[
		{"id":"review","description":"Review changes","argumentHint":"[scope]",
		 "prompt":"Review the diff.","scope":"global","source":"file",
		 "path":"/commands/review.md","enabled":true},
		{"id":"deploy","prompt":"Deploy now.","scope":"project","source":"file",
		 "path":"/ws/.artemis/commands/deploy.md","enabled":false},
		{"id":"note","prompt":"Take a note.","scope":"global","source":"config","enabled":true}]}`)
	conn := newCmdConn(t, fake)

	list, err := conn.CommandDefinitions(context.Background(), "ws_1")
	if err != nil {
		t.Fatalf("CommandDefinitions: %v", err)
	}
	if len(list.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(list.Items))
	}
	file, disabled, config := list.Items[0], list.Items[1], list.Items[2]
	if file.ArgumentHint.Or("") != "[scope]" || file.Path.Or("") != "/commands/review.md" ||
		file.Source != protocol.CommandDefinitionSourceFile || !file.Enabled {
		t.Errorf("file = %+v, want the enabled review file command", file)
	}
	if disabled.Scope != protocol.CommandDefinitionScopeProject || disabled.Enabled {
		t.Errorf("disabled = %+v, want the disabled project file command", disabled)
	}
	if config.Source != protocol.CommandDefinitionSourceConfig || config.Path.Set {
		t.Errorf("config = %+v, want the pathless inline command", config)
	}
}

// The create and update requests carry the input's fields, and absent
// optional fields stay absent — the wire's absent description is no
// description.
func TestConnectionCreateAndUpdateCommandDefinitions(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/command-definitions", http.StatusCreated, `{"id":"deploy","description":"Deploy the service",
		"argumentHint":"[env]","prompt":"Deploy now.","scope":"project","source":"file",
		"path":"/ws/.artemis/commands/deploy.md","enabled":true}`)
	conn := newCmdConn(t, fake)

	created, err := conn.CreateCommandDefinition(context.Background(), "ws_1", clientkit.CommandInput{
		Name:         "deploy",
		Description:  "Deploy the service",
		ArgumentHint: "[env]",
		Prompt:       "Deploy now.",
		Scope:        "project",
	})
	if err != nil {
		t.Fatalf("CreateCommandDefinition: %v", err)
	}
	if created.ID != "deploy" || !created.Enabled {
		t.Errorf("created = %+v, want the deploy command", created)
	}
	body := fake.lastPost("/command-definitions")
	for _, want := range []string{
		`"name":"deploy"`, `"description":"Deploy the service"`, `"argumentHint":"[env]"`,
		`"prompt":"Deploy now."`, `"scope":"project"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %s: %s", want, body)
		}
	}

	// An absent hint and description stay absent. The item route's fake key
	// is the path's last segment, "/deploy".
	fake.answer("/deploy", http.StatusOK, `{"id":"deploy","description":"D",
		"prompt":"P.","scope":"project","source":"file","enabled":true}`)
	if _, err := conn.UpdateCommandDefinition(context.Background(), "ws_1", "deploy", clientkit.CommandInput{
		Name: "deploy", Description: "D", Prompt: "P.", Scope: "project",
	}); err != nil {
		t.Fatalf("UpdateCommandDefinition: %v", err)
	}
	body = fake.lastPost("/deploy")
	if strings.Contains(body, `"argumentHint"`) {
		t.Errorf("an absent argument hint became a field: %s", body)
	}
}

// The enable toggle patches, and the delete issues a DELETE.
func TestConnectionSetCommandEnabledAndDelete(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/deploy", http.StatusOK, `{"id":"deploy","description":"D",
		"prompt":"P.","scope":"project","source":"file","enabled":false}`)
	conn := newCmdConn(t, fake)

	item, err := conn.SetCommandEnabled(context.Background(), "ws_1", "deploy", false)
	if err != nil {
		t.Fatalf("SetCommandEnabled: %v", err)
	}
	if item.Enabled {
		t.Errorf("item = %+v, want it disabled", item)
	}
	if body := fake.lastPost("/deploy"); !strings.Contains(body, `"enabled":false`) {
		t.Errorf("the patch body lost the flag: %s", body)
	}
	if err := conn.DeleteCommandDefinition(context.Background(), "ws_1", "deploy"); err != nil {
		t.Fatalf("DeleteCommandDefinition: %v", err)
	}
}
