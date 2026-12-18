package clientkit_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// The agents endpoints the Agents settings page drives: the resolved listing
// and the user agent file's create, update, enable, and delete.

func TestConnectionAgentDefinitionsReadsTheListing(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/agents", http.StatusOK, `{"items":[
		{"id":"build","name":"Build","description":"The default coding agent","prompt":"You are Artemis.",
		 "builtin":true,"scope":"global","source":"builtin","enabled":true},
		{"id":"reviewer","name":"reviewer","description":"Reviews changes","prompt":"Inspect first.",
		 "model":"local/main","mode":"subagent","tools":["read"],"builtin":false,
		 "scope":"global","source":"file","path":"/agents/reviewer.md","enabled":false}]}`)
	conn := newCmdConn(t, fake)

	list, err := conn.AgentDefinitions(context.Background(), "ws_1")
	if err != nil {
		t.Fatalf("AgentDefinitions: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(list.Items))
	}
	builtin, file := list.Items[0], list.Items[1]
	if !builtin.Builtin || builtin.Source != protocol.AgentDefinitionSourceBuiltin {
		t.Errorf("builtin = %+v, want the built-in profile", builtin)
	}
	if file.Model.Or("") != "local/main" || file.Mode.Or("") != "subagent" ||
		file.Source != protocol.AgentDefinitionSourceFile || file.Enabled {
		t.Errorf("file = %+v, want the disabled reviewer file profile", file)
	}
}

// The create and update requests carry the input's fields, and an absent
// tools list stays absent — the wire's null is the every-tool allowlist.
func TestConnectionCreateAndUpdateAgentDefinitions(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/agents", http.StatusCreated, `{"id":"reviewer","name":"reviewer",
		"description":"Reviews changes","prompt":"Inspect first.","builtin":false,
		"scope":"global","source":"file","enabled":true}`)
	conn := newCmdConn(t, fake)

	created, err := conn.CreateAgentDefinition(context.Background(), "ws_1", clientkit.AgentInput{
		Name:        "reviewer",
		Description: "Reviews changes",
		Mode:        "subagent",
		Model:       "local/main",
		Tools:       []string{"read", "edit"},
		Prompt:      "Inspect first.",
	})
	if err != nil {
		t.Fatalf("CreateAgentDefinition: %v", err)
	}
	if created.ID != "reviewer" || !created.Enabled {
		t.Errorf("created = %+v, want the reviewer profile", created)
	}
	body := fake.lastPost("/agents")
	for _, want := range []string{
		`"name":"reviewer"`, `"description":"Reviews changes"`, `"prompt":"Inspect first."`,
		`"mode":"subagent"`, `"model":"local/main"`, `"tools":["read","edit"]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %s: %s", want, body)
		}
	}

	// A nil Tools stays null, and an empty mode stays absent. The item
	// route's fake key is the path's last segment, "/reviewer".
	fake.answer("/reviewer", http.StatusOK, `{"id":"reviewer","name":"reviewer",
		"description":"D","prompt":"P.","builtin":false,"scope":"global","source":"file","enabled":true}`)
	if _, err := conn.UpdateAgentDefinition(context.Background(), "ws_1", "reviewer", clientkit.AgentInput{
		Name: "reviewer", Description: "D", Prompt: "P.",
	}); err != nil {
		t.Fatalf("UpdateAgentDefinition: %v", err)
	}
	body = fake.lastPost("/build")
	if strings.Contains(body, `"tools"`) {
		t.Errorf("a nil tools list became a field: %s", body)
	}
	if strings.Contains(body, `"mode"`) {
		t.Errorf("an absent mode became a field: %s", body)
	}
}

// The enable toggle patches, and the delete issues a DELETE.
func TestConnectionSetAgentEnabledAndDelete(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/reviewer", http.StatusOK, `{"id":"reviewer","name":"reviewer",
		"description":"D","prompt":"P.","builtin":false,"scope":"global","source":"file","enabled":false}`)
	conn := newCmdConn(t, fake)

	item, err := conn.SetAgentEnabled(context.Background(), "ws_1", "reviewer", false)
	if err != nil {
		t.Fatalf("SetAgentEnabled: %v", err)
	}
	if item.Enabled {
		t.Errorf("item = %+v, want it disabled", item)
	}
	if body := fake.lastPost("/reviewer"); !strings.Contains(body, `"enabled":false`) {
		t.Errorf("the patch body lost the flag: %s", body)
	}
	if err := conn.DeleteAgentDefinition(context.Background(), "ws_1", "reviewer"); err != nil {
		t.Fatalf("DeleteAgentDefinition: %v", err)
	}
}

// The override patch carries only the fields it sets, and an empty value
// marshals as an explicit empty string — the wire's clear signal.
func TestConnectionSetAgentOverride(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/build", http.StatusOK, `{"id":"build","name":"build","description":"D","prompt":"P.",
		"builtin":true,"scope":"global","source":"builtin","enabled":true,
		"model":"local/main","thoughtLevel":"high"}`)
	conn := newCmdConn(t, fake)

	item, err := conn.SetAgentOverride(context.Background(), "ws_1", "build", "local/main", "high")
	if err != nil {
		t.Fatalf("SetAgentOverride: %v", err)
	}
	if item.Model.Or("") != "local/main" || item.ThoughtLevel.Or("") != "high" {
		t.Errorf("item = %+v, want the merged override", item)
	}
	body := fake.lastPost("/build")
	for _, want := range []string{`"model":"local/main"`, `"thoughtLevel":"high"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the override body lost %s: %s", want, body)
		}
	}
	if _, err := conn.SetAgentOverride(context.Background(), "ws_1", "build", "", ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	body = fake.lastPost("/build")
	if !strings.Contains(body, `"model":""`) || !strings.Contains(body, `"thoughtLevel":""`) {
		t.Errorf("the clear body lost the empty fields: %s", body)
	}
}
