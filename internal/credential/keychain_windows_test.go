//go:build windows

package credential

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/secret"
)

// TestWindowsTargetFilterCarriesTheWildcard pins the CredEnumerateW contract:
// the filter is only treated as a TargetName prefix when it ends with an
// asterisk ("the filter specifies a name prefix followed by an asterisk",
// CredEnumerateW documentation). A bare "artemis/" filter matches no target,
// so enumeration would silently return nothing and the catalog would never
// see a stored credential.
func TestWindowsTargetFilterCarriesTheWildcard(t *testing.T) {
	t.Parallel()

	if windowsTargetFilter != windowsTargetPrefix+"*" {
		t.Fatalf("filter = %q, want %q", windowsTargetFilter, windowsTargetPrefix+"*")
	}
	target := windowsTarget(Service, "providers/openai")
	if !strings.HasPrefix(target, windowsTargetFilter[:len(windowsTargetFilter)-1]) {
		t.Fatalf("target %q does not begin with the filter prefix %q", target, windowsTargetFilter)
	}
}

// TestWindowsKeychainNamesFindsItsOwnItems enumerates the real Credential
// Manager: items the backend stores must come back by name, and a deleted
// item must leave the list. This is the behavioral guard for the filter
// wildcard; it writes two throwaway generic credentials and cleans them up.
func TestWindowsKeychainNamesFindsItsOwnItems(t *testing.T) {
	keychain := windowsKeychain{}
	ctx := context.Background()
	suffixes := []string{"selftest-a", "selftest-b"}
	defer func() {
		for _, suffix := range suffixes {
			_ = keychain.Delete(ctx, Service, "providers/"+suffix)
		}
	}()
	for _, suffix := range suffixes {
		if err := keychain.Set(ctx, Service, "providers/"+suffix, secret.New("selftest-"+suffix)); err != nil {
			t.Fatalf("Set providers/%s: %v", suffix, err)
		}
	}

	names, err := keychain.Names(ctx)
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	for _, suffix := range suffixes {
		if !slices.Contains(names, "providers/"+suffix) {
			t.Errorf("Names = %q, want providers/%s among them", names, suffix)
		}
	}

	for _, suffix := range suffixes {
		if err := keychain.Delete(ctx, Service, "providers/"+suffix); err != nil {
			t.Fatalf("Delete providers/%s: %v", suffix, err)
		}
	}
	names, err = keychain.Names(ctx)
	if err != nil {
		t.Fatalf("Names after delete: %v", err)
	}
	for _, suffix := range suffixes {
		if slices.Contains(names, "providers/"+suffix) {
			t.Errorf("Names after delete = %q, want providers/%s gone", names, suffix)
		}
	}
}
