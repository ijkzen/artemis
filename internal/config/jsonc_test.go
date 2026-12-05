package config

import (
	"strings"
	"testing"
)

func TestParseDocumentAcceptsJSONC(t *testing.T) {
	t.Parallel()

	document := "\ufeff{\n" +
		"  // a line comment\n" +
		"  \"$schema\": \"https://example.invalid/artemis.schema.json\",\n" +
		"  \"model\": \"openai/gpt-5\", /* a block comment */\n" +
		"  \"instructions\": [\"AGENTS.md\", \"docs/style.md\",],\n" +
		"  \"shell\": {\n" +
		"    \"path\": \"/bin/zsh\", // the comment marker // inside a string is literal\n" +
		"  },\n" +
		"}\n"

	tree, err := parseDocument([]byte(document))
	if err != nil {
		t.Fatalf("parseDocument: %v", err)
	}
	if got, want := tree["model"], any("openai/gpt-5"); got != want {
		t.Errorf("model = %#v, want %#v", got, want)
	}
	if got, want := tree["$schema"], any("https://example.invalid/artemis.schema.json"); got != want {
		t.Errorf("$schema = %#v, want %#v", got, want)
	}
	instructions, ok := tree["instructions"].([]any)
	if !ok || len(instructions) != 2 {
		t.Fatalf("instructions = %#v, want two entries", tree["instructions"])
	}
	shell, ok := tree["shell"].(map[string]any)
	if !ok || shell["path"] != "/bin/zsh" {
		t.Errorf("shell = %#v, want path /bin/zsh", tree["shell"])
	}
}

func TestParseDocumentKeepsCommentMarkersInsideStrings(t *testing.T) {
	t.Parallel()

	document := `{"prompt":"keep // this and /* this */", "url":"https://host/path?q=a//b"}`
	tree, err := parseDocument([]byte(document))
	if err != nil {
		t.Fatalf("parseDocument: %v", err)
	}
	if got, want := tree["prompt"], any("keep // this and /* this */"); got != want {
		t.Errorf("prompt = %#v, want %#v", got, want)
	}
	if got, want := tree["url"], any("https://host/path?q=a//b"); got != want {
		t.Errorf("url = %#v, want %#v", got, want)
	}
}

func TestParseDocumentHandlesEscapedQuotes(t *testing.T) {
	t.Parallel()

	document := `{"a":"say \"//\" and \\", "b": 1}`
	tree, err := parseDocument([]byte(document))
	if err != nil {
		t.Fatalf("parseDocument: %v", err)
	}
	if got, want := tree["a"], any(`say "//" and \`); got != want {
		t.Errorf("a = %#v, want %#v", got, want)
	}
}

func TestParseDocumentRejectsMalformedDocuments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		document string
		want     string
	}{
		{name: "unterminated block comment", document: `{"a":1} /*`, want: "comment"},
		{name: "unterminated string", document: `{"a":"x}`, want: "string"},
		{name: "trailing garbage", document: `{"a":1} {"b":2}`, want: "trailing"},
		{name: "missing value", document: `{"a":,}`, want: "invalid"},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseDocument([]byte(test.document))
			if err == nil {
				t.Fatalf("parseDocument(%q) = nil, want an error", test.document)
			}
			if !strings.Contains(strings.ToLower(err.Error()), test.want) {
				t.Errorf("error = %q, want it to mention %q", err, test.want)
			}
		})
	}
}

func TestParseDocumentEmptyCommentOnlyIsEmptyObject(t *testing.T) {
	t.Parallel()

	for _, document := range []string{"", "\n// nothing here\n", " /* just a comment */ "} {
		tree, err := parseDocument([]byte(document))
		if err != nil {
			t.Fatalf("parseDocument(%q): %v", document, err)
		}
		if len(tree) != 0 {
			t.Errorf("parseDocument(%q) = %#v, want empty object", document, tree)
		}
	}
}

func TestParseDocumentRejectsTrailingCommasOnlyOutsideJSONC(t *testing.T) {
	t.Parallel()

	// A comma inside a string is data, not a trailing comma.
	tree, err := parseDocument([]byte(`{"a":",}", "b":[1,]}`))
	if err != nil {
		t.Fatalf("parseDocument: %v", err)
	}
	if got, want := tree["a"], any(",}"); got != want {
		t.Errorf("a = %#v, want %#v", got, want)
	}
}
