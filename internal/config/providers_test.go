package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/secret"
)

// The provider editor's manager seam: the global provider declarations are
// read, written, and removed with a base revision, and every write keeps
// the document's comments.

var providerFields = config.ProviderFields{
	Name:     "OpenAI",
	Protocol: "openai-chat",
	BaseURL:  "https://api.openai.com/v1",
	Auth:     config.Auth{Type: config.AuthStore},
}

func TestPutProviderWritesTheGlobalDocument(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.jsonc")
	writeFile(t, path, `{
  // The model providers. Credentials live in the store.
  "providers": {
    "openai": {
      "protocol": "openai-chat",
      "baseURL": "https://api.openai.com/v1",
      "auth": {"type": "store"}
    }
  }
}`)
	manager := newManager(t, f, config.Options{})
	before := manager.Global().Revision

	resolved, err := manager.PutProvider("openai", config.ProviderFields{
		Name:     "OpenAI",
		Protocol: "openai-responses",
		BaseURL:  "https://api.openai.com/v1",
		Auth:     config.Auth{Type: config.AuthStore},
	}, before)
	if err != nil {
		t.Fatalf("PutProvider: %v", err)
	}
	if resolved.Revision == before {
		t.Errorf("the revision did not change under the write")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), "// The model providers.") {
		t.Errorf("the leading comment was lost:\n%s", data)
	}
	provider, ok := manager.GetProvider("openai")
	if !ok {
		t.Fatalf("the provider never landed")
	}
	if provider.Protocol != "openai-responses" {
		t.Errorf("protocol = %q, want openai-responses", provider.Protocol)
	}
	if provider.Name != "OpenAI" {
		t.Errorf("name = %q, want OpenAI", provider.Name)
	}
}

func TestPutProviderCreatesAProviderAndItsEntry(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.jsonc")
	writeFile(t, path, "{\n  // Annotated.\n  \"model\": \"openai/gpt-5\"\n}")
	manager := newManager(t, f, config.Options{})
	before := manager.Global().Revision

	resolved, err := manager.PutProvider("ollama", config.ProviderFields{
		Name:     "Ollama",
		Protocol: "openai-chat",
		BaseURL:  "http://localhost:11434",
		Auth:     config.Auth{Type: config.AuthNone},
	}, before)
	if err != nil {
		t.Fatalf("PutProvider: %v", err)
	}
	if resolved.Revision == before {
		t.Errorf("the revision did not change")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), "// Annotated.") {
		t.Errorf("the comment was lost:\n%s", data)
	}
	if _, ok := manager.GetProvider("ollama"); !ok {
		t.Errorf("the created provider is missing")
	}
	if manager.Global().Settings.Model != "openai/gpt-5" {
		t.Errorf("model = %q, want the untouched value", manager.Global().Settings.Model)
	}
}

func TestPutProviderEnforcesTheBaseRevision(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.jsonc")
	writeFile(t, path, `{"providers": {"openai": {"protocol": "openai-chat"}}}`)
	manager := newManager(t, f, config.Options{})

	resolved, err := manager.PutProvider("openai", providerFields, "cfg_00000000000000000000000000000000")
	if err == nil {
		t.Fatalf("a stale base revision was accepted: %v", resolved.Revision)
	}
	var conflict *config.ProviderRevisionError
	if !errors.As(err, &conflict) {
		t.Fatalf("the error is not a revision conflict: %v", err)
	}
	if _, ok := manager.GetProvider("openai"); !ok {
		t.Errorf("the provider vanished under the refused write")
	}
	if manager.Global().Settings.Providers["openai"].Protocol != "openai-chat" {
		t.Errorf("the refused write changed the provider")
	}
}

func TestPutProviderRefusesALiteralCredential(t *testing.T) {
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	fields := providerFields
	fields.Auth = config.Auth{Type: config.AuthValue, Value: secret.New("sk-literal")}

	if _, err := manager.PutProvider("openai", fields, manager.Global().Revision); err == nil {
		t.Fatalf("a literal credential was accepted")
	}
	if _, ok := manager.GetProvider("openai"); ok {
		t.Errorf("the refused write created the provider")
	}
}

func TestPutProviderValidatesFields(t *testing.T) {
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision

	for _, name := range []string{"", "has space", "-leading"} {
		if _, err := manager.PutProvider(name, providerFields, revision); err == nil {
			t.Errorf("the provider ID %q was accepted", name)
		}
	}
	badProtocol := providerFields
	badProtocol.Protocol = "graphql"
	if _, err := manager.PutProvider("openai", badProtocol, revision); err == nil {
		t.Errorf("an unknown protocol was accepted")
	}
	badURL := providerFields
	badURL.BaseURL = "not a url"
	if _, err := manager.PutProvider("openai", badURL, revision); err == nil {
		t.Errorf("an unparseable base URL was accepted")
	}
}

// The base URL's shape is the one the runtime enforces, so a provider the
// editor writes can never be permanently unavailable for its shape: userinfo
// and fragments are refused, and a public endpoint always speaks HTTPS.
func TestPutProviderAppliesTheRuntimeBaseURLShape(t *testing.T) {
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision

	for _, base := range []string{
		"https://user:pass@api.example.test/v1",
		"https://api.example.test/v1#fragment",
		"http://api.example.test/v1",
		"http://api.example.test/v1?key=secret",
	} {
		fields := providerFields
		fields.BaseURL = base
		if _, err := manager.PutProvider("openai", fields, revision); err == nil {
			t.Errorf("the base URL %q was accepted", base)
		}
		if _, ok := manager.GetProvider("openai"); ok {
			t.Errorf("the refused base URL %q wrote the provider", base)
		}
	}
	for _, base := range []string{
		"https://api.example.test/v1",
		"http://localhost:11434",
		"http://127.0.0.1:11434/v1",
		"http://10.0.0.9:8080/v1",
	} {
		fields := providerFields
		fields.BaseURL = base
		// Every accepted write moves the revision; read it again.
		current := manager.Global().Revision
		if _, err := manager.PutProvider("openai", fields, current); err != nil {
			t.Errorf("the base URL %q was refused: %v", base, err)
		}
	}
}

func TestPutProviderRefusesAProjectProvider(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.root, ".artemis", "artemis.jsonc"),
		`{"providers": {"local": {"protocol": "openai-chat", "baseURL": "http://localhost:9999", "auth": {"type": "none"}}}}`)
	manager := newManager(t, f, config.Options{})
	manager.WatchWorkspace(f.root)
	manager.Resolve(f.root)
	revision := manager.Global().Revision

	if _, err := manager.PutProvider("local", providerFields, revision); err == nil {
		t.Fatalf("a project provider was written")
	} else {
		var managed *config.ProviderManagedError
		if !errors.As(err, &managed) {
			t.Fatalf("the error is not a managed-provider refusal: %v", err)
		}
	}
	if _, err := manager.DeleteProvider("local", revision); err == nil {
		t.Fatalf("a project provider was deleted")
	}
}

func TestDeleteProviderRemovesTheEntry(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.jsonc")
	writeFile(t, path, `{
  // The model providers.
  "providers": {
    "openai": {"protocol": "openai-chat", "baseURL": "https://api.openai.com/v1"},
    "ollama": {"protocol": "openai-chat", "baseURL": "http://localhost:11434", "auth": {"type": "none"}}
  }
}`)
	manager := newManager(t, f, config.Options{})
	before := manager.Global().Revision

	resolved, err := manager.DeleteProvider("openai", before)
	if err != nil {
		t.Fatalf("DeleteProvider: %v", err)
	}
	if resolved.Revision == before {
		t.Errorf("the revision did not change under the delete")
	}
	if _, ok := manager.GetProvider("openai"); ok {
		t.Errorf("the provider survived the delete")
	}
	if _, ok := manager.GetProvider("ollama"); !ok {
		t.Errorf("the sibling provider vanished")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), "// The model providers.") {
		t.Errorf("the comment was lost:\n%s", data)
	}
}

func TestDeleteProviderResetsACatalogProviderQuietly(t *testing.T) {
	// A catalog provider has no configured entry: the reset is a no-op
	// that still enforces the base revision.
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision

	resolved, err := manager.DeleteProvider("ollama", revision)
	if err != nil {
		t.Fatalf("DeleteProvider: %v", err)
	}
	if resolved.Revision != revision {
		t.Errorf("a no-op reset changed the revision")
	}
	if _, err := manager.DeleteProvider("ollama", "cfg_00000000000000000000000000000000"); err == nil {
		t.Errorf("a stale base revision was accepted on a no-op reset")
	}
}

func TestDeleteProviderRefusesTheDefault(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"),
		`{"model": "openai/gpt-5", "providers": {"openai": {"protocol": "openai-chat", "baseURL": "https://api.openai.com/v1"}}}`)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision

	_, err := manager.DeleteProvider("openai", revision)
	if err == nil {
		t.Fatalf("the default provider was deleted")
	}
	var refused *config.ProviderDefaultError
	if !errors.As(err, &refused) {
		t.Fatalf("the error is not a default-provider refusal: %v", err)
	}
	if refused.Provider != "openai" {
		t.Errorf("refused.Provider = %q, want openai", refused.Provider)
	}
	if _, ok := manager.GetProvider("openai"); !ok {
		t.Errorf("the provider vanished under the refused delete")
	}
}

func TestDeleteProviderEnforcesTheBaseRevision(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"),
		`{"providers": {"openai": {"protocol": "openai-chat", "baseURL": "https://api.openai.com/v1"}}}`)
	manager := newManager(t, f, config.Options{})

	if _, err := manager.DeleteProvider("openai", "cfg_00000000000000000000000000000000"); err == nil {
		t.Fatalf("a stale base revision was accepted")
	}
	if _, ok := manager.GetProvider("openai"); !ok {
		t.Errorf("the provider vanished under the refused delete")
	}
}
