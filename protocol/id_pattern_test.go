package protocol_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/go-faster/yaml"

	"github.com/ijkzen/artemis/protocol"
)

// TestValidIDMatchesOpenAPI keeps the hand-written validator and the published
// ID schema from drifting. The OpenAPI document is the wire contract; the Go
// helper is what server and SDK code call.
func TestValidIDMatchesOpenAPI(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read OpenAPI document: %v", err)
	}

	var spec struct {
		Components struct {
			Schemas struct {
				ID struct {
					Pattern string `yaml:"pattern"`
				} `yaml:"ID"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse OpenAPI document: %v", err)
	}
	if spec.Components.Schemas.ID.Pattern == "" {
		t.Fatal("OpenAPI ID schema has no pattern")
	}
	specPattern, err := regexp.Compile(spec.Components.Schemas.ID.Pattern)
	if err != nil {
		t.Fatalf("compile OpenAPI ID pattern: %v", err)
	}

	ids := []string{
		"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"todo_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"kdc_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"",
		"0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"xx_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"ws_0192f3a0-7b1c-4d2e-8f3a-123456789abc",
		"ws_0192f3a0-7b1c-7d2e-cf3a-123456789abc",
		"ws_0192F3A0-7B1C-7D2E-8F3A-123456789ABC",
	}
	for _, id := range ids {
		if got, want := protocol.ValidID(id), specPattern.MatchString(id); got != want {
			t.Errorf("ValidID(%q) = %v, OpenAPI pattern = %v", id, got, want)
		}
	}
}
