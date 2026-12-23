package clientcore_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

func TestMCPFormJSONRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	// A form with all declaration fields serializes to JSON and parses back
	// without losing transport, timeout, maps, protocol, or isolation.
	form := clientcore.MCPFormState{
		Name: "memory", Kind: "stdio", Command: "npx", Args: "-y server-memory",
		Timeout: "45000", Env: `{"API_KEY":"secret"}`, ProtocolVersion: "legacy",
		Isolation: true, Enabled: true,
	}
	if !clientcore.MCPFormValid(form) {
		t.Fatal("a complete form failed validation")
	}
	encoded := clientcore.MCPFormToJSON(form)
	back, errKey, _ := clientcore.MCPJSONToForm(encoded)
	if errKey != "" {
		t.Fatalf("round-trip parse failed: %s", errKey)
	}
	if back.Name != form.Name || back.Command != form.Command || back.Args != form.Args ||
		back.Timeout != form.Timeout || back.ProtocolVersion != "legacy" ||
		!back.Isolation || !back.Enabled || !strings.Contains(back.Env, "API_KEY") {
		t.Fatalf("round-trip lost fields: %+v", back)
	}

	in := clientcore.MCPInputOf(form)
	in.Replace = true
	if len(in.Command) != 3 || in.Command[0] != "npx" || in.TimeoutMs != 45000 ||
		in.Env["API_KEY"] != "secret" || in.Isolation != "workspace" {
		t.Fatalf("input mapping wrong: %+v", in)
	}

	for _, tc := range []struct {
		name string
		json string
		key  string
	}{
		{"bad syntax", "{", "settings.mcp.form.jsonParseError"},
		{"multiple servers", `{"a":{"command":"x"},"b":{"command":"y"}}`, "settings.mcp.form.jsonMultipleServers"},
		{"sse refused", `{"mcpServers":{"s":{"type":"sse","url":"https://example.com"}}}`, "settings.mcp.form.jsonUnsupportedType"},
		{"unknown field", `{"command":"x","extra":1}`, "settings.mcp.form.jsonUnsupportedKey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, key, _ := clientcore.MCPJSONToForm(tc.json); key != tc.key {
				t.Errorf("error key = %q, want %q", key, tc.key)
			}
		})
	}
	if clientcore.MCPFormValid(clientcore.MCPFormState{Kind: "stdio", Name: "bad name", Command: "x"}) {
		t.Error("name with spaces passed the server name rule")
	}
	if clientcore.MCPFormValid(clientcore.MCPFormState{Kind: "http", Name: "ok", URL: "https://x", Headers: `{"a":1}`}) {
		t.Error("non-string header map passed validation")
	}
}
