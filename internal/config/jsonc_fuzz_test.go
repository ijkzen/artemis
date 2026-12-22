package config_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// FuzzParseDocument feeds the JSONC reader arbitrary bytes. The invariant:
// it never panics, it either fails or returns a non-nil object tree, and it
// is deterministic — the same bytes always produce the same answer — so a
// hand-edited config or an import can never wedge the resolution layer.
func FuzzParseDocument(f *testing.F) {
	// The shapes the reader is documented to accept and to refuse.
	f.Add([]byte(`{"model":"gpt"}`))
	f.Add([]byte("// comment\n{\"model\":\"gpt\"}"))
	f.Add([]byte(`{"a":[1,2,],"b":3,}`))
	f.Add([]byte(`{"s":"back\\slash \"quote"}`))
	f.Add([]byte("\xef\xbb\xbf{\"model\":\"gpt\"}")) // BOM prefix
	f.Add([]byte(`{"a":{"b":[1,{"c":"// not a comment"}]}}`))
	f.Add([]byte(`{"x":1} trailing`))
	f.Add([]byte(""))
	f.Add([]byte("   \n\t "))
	f.Add([]byte("// only a comment"))
	f.Add([]byte("{"))
	f.Add([]byte(`"a string"`))
	f.Add([]byte("[1]"))
	f.Add([]byte(`{"a":"`)) // unterminated string
	f.Add([]byte("/* unterminated"))
	f.Add([]byte(`{"a":` + strings.Repeat("[", 400) + strings.Repeat("]", 400) + `}`))
	f.Add([]byte(`{"a":"` + strings.Repeat("x", 4096) + `"}`))
	f.Add([]byte("{\"a\":\x00}"))
	f.Add([]byte(`{"shell":{"env":{"A":"{env:HOME}"}}}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		tree, err := config.ParseDocument(data)
		if err != nil {
			return
		}
		if tree == nil {
			t.Fatal("ParseDocument succeeded with a nil tree")
		}
		again, err := config.ParseDocument(data)
		if err != nil {
			t.Fatalf("a second read of the same bytes failed: %v", err)
		}
		if fmt.Sprint(tree) != fmt.Sprint(again) {
			t.Fatal("ParseDocument is not deterministic for the same bytes")
		}
	})
}
