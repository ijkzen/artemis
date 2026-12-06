package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// TestEmbeddedSnapshotMatchesDigestPin proves the embedded models.dev snapshot
// is byte-identical to the committed digest pin (SUP-5, ST-58): a snapshot
// updated without regenerating the pin fails the build.
func TestEmbeddedSnapshotMatchesDigestPin(t *testing.T) {
	pin, err := os.ReadFile("models.dev.json.gz.sha256")
	if err != nil {
		t.Fatalf("read the digest pin: %v", err)
	}
	fields := strings.Fields(string(pin))
	if len(fields) == 0 {
		t.Fatal("the digest pin is empty")
	}
	if len(fields) > 1 && fields[1] != "models.dev.json.gz" {
		t.Errorf("the digest pin names %q, want models.dev.json.gz", fields[1])
	}
	digest := sha256.Sum256(embeddedSnapshot)
	if got := hex.EncodeToString(digest[:]); got != fields[0] {
		t.Fatalf("embedded snapshot digest = %s, want the pinned %s; regenerate the pin after refreshing the snapshot", got, fields[0])
	}
}
