package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: extraction model params select the lowest declared variant in
// declaration order and cap maxOutputTokens at min(5000, model output limit).
func TestMemoryModelOptionsSelectsLowestVariantAndCaps5000(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	configHome := filepath.Join(base, "cfg")
	if err := os.MkdirAll(configHome, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgJSON := `{
	  "providers": {
	    "local": {
	      "protocol": "openai-chat",
	      "baseURL": "http://127.0.0.1:9/v1",
	      "auth": {"type": "none"},
	      "models": {
	        "big": {
	          "limit": {"context": 4096, "output": 8000},
	          "variants": [
	            {"id": "minimal-eff", "settings": {"reasoningEffort": "low"}},
	            {"id": "heavy-eff", "settings": {"reasoningEffort": "high"}}
	          ]
	        },
	        "small": {"limit": {"context": 4096, "output": 900}}
	      }
	    }
	  }
	}`
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := config.New(config.Options{Home: base, ConfigHome: configHome})
	mgr.Close()
	defer mgr.Close()

	service, err := catalog.New(catalog.Options{
		Dir:            filepath.Join(base, "catalog"),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		Config: func(context.Context, string) (*config.Resolved, error) {
			return mgr.Global(), nil
		},
		Providers: func(context.Context, string) ([]catalog.Status, error) {
			return []catalog.Status{{
				ID: "local", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:9/v1", Available: true,
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	fn := memoryModelOptionsFunc(service)
	gotRef, maxOut := fn(context.Background(), "", "local/big#heavy-eff")
	if gotRef != "local/big#minimal-eff" || maxOut != 5000 {
		t.Fatalf("big model extraction params = (%q, %d), want (local/big#minimal-eff, 5000)", gotRef, maxOut)
	}
	_, smallOut := fn(context.Background(), "", "local/small")
	if smallOut != 900 {
		t.Fatalf("small model maxOutputTokens = %d, want 900 (respects smaller model limit)", smallOut)
	}
}
