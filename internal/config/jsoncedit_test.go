package config

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The JSONC member editor splices one member of a document while keeping
// every other byte — the comments around it included — where it was. The
// provider editor writes through it, so a hand-annotated configuration file
// never loses its notes.

// edited is the round-trip check: the document still parses, and the value
// at path is the one the edit wrote.
func edited(t *testing.T, data []byte, path []string) map[string]any {
	t.Helper()
	tree, err := parseDocument(data)
	if err != nil {
		t.Fatalf("the edited document no longer parses: %v\n%s", err, data)
	}
	node := tree
	for i, key := range path[:len(path)-1] {
		child, ok := asMap(node[key])
		if !ok {
			t.Fatalf("path %v: %q is not an object", path[:i+1], key)
		}
		node = child
	}
	last := path[len(path)-1]
	value, ok := asMap(node[last])
	if !ok {
		t.Fatalf("path %v: %q is not an object: %v", path, last, node[last])
	}
	return value
}

func TestEditJSONCMemberPreservesCommentsAroundTheEditedEntry(t *testing.T) {
	data := []byte(`{
  // The catalog providers are the defaults; an entry here overrides one.
  "model": "openai/gpt-5",
  "providers": {
    // Local LLM box.
    "ollama": {
      "protocol": "openai-chat",
      "baseURL": "http://localhost:11434"
      // No credential: local.
    },
    "openai": {
      "protocol": "openai-chat",
      "baseURL": "https://api.openai.com/v1",
      // key lives in the store
      "auth": {"type": "store"}
    }
  }
}`)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "baseURL"}, "https://api.openai.com/v1/")
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	if !strings.Contains(string(out), "// The catalog providers are the defaults") {
		t.Errorf("the leading comment was lost:\n%s", out)
	}
	if !strings.Contains(string(out), "// Local LLM box.") {
		t.Errorf("a sibling entry's comment was lost:\n%s", out)
	}
	if !strings.Contains(string(out), "// key lives in the store") {
		t.Errorf("the entry's own comment was lost:\n%s", out)
	}
	if !strings.Contains(string(out), "// No credential: local.") {
		t.Errorf("another entry's trailing comment was lost:\n%s", out)
	}
	entry := edited(t, out, []string{"providers", "openai"})
	if entry["baseURL"] != "https://api.openai.com/v1/" {
		t.Errorf("baseURL = %v, want the written value", entry["baseURL"])
	}
	if entry["protocol"] != "openai-chat" {
		t.Errorf("protocol = %v, want the untouched value", entry["protocol"])
	}
	other := edited(t, out, []string{"providers", "ollama"})
	if other["baseURL"] != "http://localhost:11434" {
		t.Errorf("the sibling entry changed: %v", other)
	}
	if tree, err := parseDocument(out); err != nil || tree["model"] != "openai/gpt-5" {
		t.Errorf("model = %v (err %v), want the untouched value", tree["model"], err)
	}
}

func TestEditJSONCMemberCreatesMissingParents(t *testing.T) {
	data := []byte(`{
  // Only the model is set so far.
  "model": "openai/gpt-5"
}`)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "protocol"}, "openai-chat")
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	if !strings.Contains(string(out), "// Only the model is set so far.") {
		t.Errorf("the comment was lost:\n%s", out)
	}
	entry := edited(t, out, []string{"providers", "openai"})
	if entry["protocol"] != "openai-chat" {
		t.Errorf("protocol = %v, want the written value", entry["protocol"])
	}
	if tree, _ := parseDocument(out); tree["model"] != "openai/gpt-5" {
		t.Errorf("model = %v, want the untouched value", tree["model"])
	}
}

func TestEditJSONCMemberInsertsIntoEmptyDocument(t *testing.T) {
	out, err := EditJSONCMember(nil, []string{"providers", "openai", "protocol"}, "openai-chat")
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	entry := edited(t, out, []string{"providers", "openai"})
	if entry["protocol"] != "openai-chat" {
		t.Errorf("protocol = %v, want the written value", entry["protocol"])
	}
}

func TestEditJSONCMemberInsertsNewMemberAfterTheLast(t *testing.T) {
	data := []byte(`{
  "providers": {
    "openai": {"protocol": "openai-chat"}
    // The last entry is commented.
  }
}`)
	out, err := EditJSONCMember(data, []string{"providers", "ollama"}, map[string]any{
		"protocol": "openai-chat",
	})
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	if !strings.Contains(string(out), "// The last entry is commented.") {
		t.Errorf("the trailing comment was lost:\n%s", out)
	}
	if tree, err := parseDocument(out); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	} else {
		providers, _ := asMap(tree["providers"])
		if _, ok := providers["openai"]; !ok {
			t.Errorf("openai vanished:\n%s", out)
		}
		if _, ok := providers["ollama"]; !ok {
			t.Errorf("ollama never landed:\n%s", out)
		}
	}
}

func TestEditJSONCMemberReplacesMultiLineValueInOneLineDocument(t *testing.T) {
	data := []byte(`{"providers": {"openai": {"protocol": "openai-chat"}}}`)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "disabled"}, true)
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	if strings.Contains(string(out), "\n") {
		t.Errorf("a one-line document grew newlines:\n%s", out)
	}
	entry := edited(t, out, []string{"providers", "openai"})
	if entry["disabled"] != true {
		t.Errorf("disabled = %v, want true", entry["disabled"])
	}
}

func TestEditJSONCMemberWritesStructuredValues(t *testing.T) {
	data := []byte(`{"providers": {}}`)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "auth"}, map[string]any{
		"type": "env", "env": []string{"OPENAI_API_KEY"},
	})
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	entry := edited(t, out, []string{"providers", "openai"})
	auth, ok := entry["auth"].(map[string]any)
	if !ok {
		t.Fatalf("auth = %v, want an object", entry["auth"])
	}
	if auth["type"] != "env" || !reflect.DeepEqual(auth["env"], []any{"OPENAI_API_KEY"}) {
		t.Errorf("auth = %v, want the written shape", auth)
	}
}

func TestRemoveJSONCMemberKeepsTheRest(t *testing.T) {
	data := []byte(`{
  "providers": {
    "openai": {"protocol": "openai-chat"},
    // The local box.
    "ollama": {"protocol": "openai-chat"}
  },
  "model": "openai/gpt-5"
}`)
	out, err := RemoveJSONCMember(data, []string{"providers", "openai"})
	if err != nil {
		t.Fatalf("RemoveJSONCMember: %v", err)
	}
	if !strings.Contains(string(out), "// The local box.") {
		t.Errorf("the comment was lost:\n%s", out)
	}
	tree, err := parseDocument(out)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	providers, _ := asMap(tree["providers"])
	if _, ok := providers["openai"]; ok {
		t.Errorf("openai survived the removal:\n%s", out)
	}
	if _, ok := providers["ollama"]; !ok {
		t.Errorf("ollama vanished:\n%s", out)
	}
	if tree["model"] != "openai/gpt-5" {
		t.Errorf("model = %v, want the untouched value", tree["model"])
	}
}

func TestRemoveJSONCMembersLastMemberLeavesTheObject(t *testing.T) {
	data := []byte(`{
  "providers": {"openai": {"protocol": "openai-chat"}}
}`)
	out, err := RemoveJSONCMember(data, []string{"providers", "openai"})
	if err != nil {
		t.Fatalf("RemoveJSONCMember: %v", err)
	}
	tree, err := parseDocument(out)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	providers, _ := asMap(tree["providers"])
	if len(providers) != 0 {
		t.Errorf("providers = %v, want empty", providers)
	}
}

// A document may open with a UTF-8 BOM; the loader accepts one, so the
// editor edits one, keeping the mark in place.
func TestEditJSONCMemberAcceptsABOM(t *testing.T) {
	data := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{
  // Annotated.
  "providers": {"openai": {"protocol": "openai-chat"}}
}`)...)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "disabled"}, true)
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	if !bytes.HasPrefix(out, []byte{0xef, 0xbb, 0xbf}) {
		t.Errorf("the byte-order mark was lost:\n%s", out)
	}
	if !strings.Contains(string(out), "// Annotated.") {
		t.Errorf("the comment was lost:\n%s", out)
	}
	if tree, err := parseDocument(out); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	} else {
		providers, _ := asMap(tree["providers"])
		entry, _ := asMap(providers["openai"])
		if entry["disabled"] != true {
			t.Errorf("disabled = %v, want true", entry["disabled"])
		}
	}
	removed, err := RemoveJSONCMember(data, []string{"providers", "openai"})
	if err != nil {
		t.Fatalf("RemoveJSONCMember: %v", err)
	}
	if !bytes.HasPrefix(removed, []byte{0xef, 0xbb, 0xbf}) {
		t.Errorf("the byte-order mark was lost:\n%s", removed)
	}
	if tree, err := parseDocument(removed); err != nil {
		t.Fatalf("parse: %v\n%s", err, removed)
	} else if _, ok := tree["providers"]; !ok {
		t.Errorf("the providers object vanished:\n%s", removed)
	}
}

func TestEditJSONCMemberRejectsUnusablePaths(t *testing.T) {
	data := []byte(`{"providers": "not an object"}`)
	if _, err := EditJSONCMember(data, []string{"providers", "openai", "protocol"}, "openai-chat"); err == nil {
		t.Errorf("descending into a non-object succeeded")
	}
	if _, err := EditJSONCMember([]byte(`[1,2]`), []string{"providers"}, map[string]any{}); err == nil {
		t.Errorf("a top-level array accepted a member")
	}
	if _, err := EditJSONCMember([]byte(`{`), []string{"providers", "openai"}, map[string]any{}); err == nil {
		t.Errorf("a broken document accepted an edit")
	}
}

// The editor's writes stay round-trippable through encoding/json, the way
// the caller marshals the fields: numbers keep their integer shape.
func TestEditJSONCMemberKeepsNumbers(t *testing.T) {
	data := []byte(`{"providers": {"openai": {"protocol": "openai-chat"}}}`)
	out, err := EditJSONCMember(data, []string{"providers", "openai", "body"}, map[string]any{
		"max_tokens": 1024,
	})
	if err != nil {
		t.Fatalf("EditJSONCMember: %v", err)
	}
	raw, err := json.Marshal(edited(t, out, []string{"providers", "openai"}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"max_tokens":1024`) {
		t.Errorf("the number changed shape: %s", raw)
	}
}
