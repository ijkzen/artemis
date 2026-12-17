package protocol_test

import (
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

func TestNewIDProducesPrefixedUUIDv7(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{protocol.PrefixWorkspace, protocol.PrefixSession, protocol.PrefixEvent} {
		id := protocol.NewID(prefix)
		if !protocol.ValidID(id) {
			t.Errorf("NewID(%q) = %q, not a valid prefixed UUIDv7", prefix, id)
		}
		if !strings.HasPrefix(id, prefix) {
			t.Errorf("NewID(%q) = %q, missing the prefix", prefix, id)
		}
	}
}

func TestNewIDRejectsUnknownPrefix(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("NewID with an unknown prefix did not panic")
		}
	}()
	protocol.NewID("xx_")
}

func TestNewIDsAreUnique(t *testing.T) {
	t.Parallel()

	seen := make(map[string]struct{}, 1000)
	for range 1000 {
		id := protocol.NewID(protocol.PrefixEvent)
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate ID %q within one millisecond", id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewIDsSortByCreationTime(t *testing.T) {
	t.Parallel()

	older := protocol.NewID(protocol.PrefixSession)
	time.Sleep(2 * time.Millisecond)
	newer := protocol.NewID(protocol.PrefixSession)

	// The 48-bit Unix millisecond timestamp leads the UUID, so the IDs sort
	// in creation order as strings.
	if older >= newer {
		t.Errorf("IDs are not time-ordered: %q then %q", older, newer)
	}
}

// Ordering by millisecond is not enough: IDs minted back to back mostly share
// one, and whatever lists them in creation order relies on their order there.
func TestNewIDsSortInCreationOrder(t *testing.T) {
	t.Parallel()

	previous := ""
	for i := range 20000 {
		id := protocol.NewID(protocol.PrefixWorkspace)
		if !protocol.ValidID(id) {
			t.Fatalf("ID %d = %q is not a valid prefixed UUIDv7", i, id)
		}
		if previous != "" && id <= previous {
			t.Fatalf("ID %d = %q does not sort after %q", i, id, previous)
		}
		previous = id
	}
}

// The loose-task workspace ID is a reserved constant clients and the server
// share, so it must pass the same wire validation as any minted ID.
func TestLooseWorkspaceIDIsAValidWireID(t *testing.T) {
	t.Parallel()

	if !protocol.ValidID(protocol.LooseWorkspaceID) {
		t.Errorf("LooseWorkspaceID = %q is not a valid prefixed UUIDv7", protocol.LooseWorkspaceID)
	}
	if !protocol.IsLooseWorkspace(protocol.LooseWorkspaceID) {
		t.Error("IsLooseWorkspace rejected the reserved ID")
	}
	if protocol.IsLooseWorkspace(protocol.NewID(protocol.PrefixWorkspace)) {
		t.Error("IsLooseWorkspace matched a fresh workspace ID")
	}
}
