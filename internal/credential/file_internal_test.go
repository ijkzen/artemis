package credential

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"

	"github.com/ijkzen/artemis/internal/secret"
)

// TestFileBackendAcceptsANullPayload covers an age file whose payload decodes
// to a nil map: a later Set must not panic or lose the write.
func TestFileBackendAcceptsANullPayload(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "credentials.age")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	recipient, err := age.NewScryptRecipient("payload passphrase")
	if err != nil {
		t.Fatalf("recipient: %v", err)
	}
	recipient.SetWorkFactor(10)
	writer, err := age.Encrypt(file, recipient)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := writer.Write([]byte("null")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}

	backend := &fileBackend{path: path, passphrase: "payload passphrase", workFactor: 10}
	ctx := context.Background()
	if err := backend.Set(ctx, "providers/openai", secret.New("value")); err != nil {
		t.Fatalf("Set after a null payload: %v", err)
	}
	got, err := backend.Get(ctx, "providers/openai")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Value() != "value" {
		t.Error("Get returned a different value")
	}
}
