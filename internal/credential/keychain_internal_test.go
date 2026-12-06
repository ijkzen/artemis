package credential

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/secret"
)

const adapterCanary = "sk-adapter-canary-0123456789"

func TestSecurityKeychainPutsTheValueOnStdin(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{}
	keychain := &securityKeychain{name: "security", run: runner.run}
	value := secret.New(adapterCanary)
	if err := keychain.Set(context.Background(), Service, "providers/openai", value); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(runner.calls))
	}
	call := runner.calls[0]
	if call.name != "security" || len(call.args) != 1 || call.args[0] != "-i" {
		t.Fatalf("command = %s %v, want security -i", call.name, call.args)
	}
	if strings.Contains(strings.Join(call.args, " "), adapterCanary) {
		t.Fatal("secret appears in the command arguments")
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(adapterCanary))
	if !strings.Contains(call.stdin, encoded) {
		t.Errorf("stdin = %q, want the encoded secret", call.stdin)
	}
	if strings.Contains(call.stdin, adapterCanary) {
		t.Errorf("stdin = %q, want only the encoded secret", call.stdin)
	}
}

func TestSecurityKeychainReadsTheValueFromStdout(t *testing.T) {
	t.Parallel()

	encoded := base64.RawURLEncoding.EncodeToString([]byte(adapterCanary))
	runner := &fakeRunner{out: encoded + "\n"}
	keychain := &securityKeychain{name: "security", run: runner.run}
	got, err := keychain.Get(context.Background(), Service, "providers/openai")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Value() != adapterCanary {
		t.Errorf("Get = %q, want the decoded secret", got.Value())
	}
	call := runner.calls[0]
	if strings.Contains(strings.Join(call.args, " "), adapterCanary) {
		t.Fatal("secret appears in the command arguments")
	}
	if !strings.Contains(call.stdin, "find-generic-password") {
		t.Errorf("stdin = %q, want a find command", call.stdin)
	}
}

func TestSecurityKeychainMapsNotInstalledAndNotFound(t *testing.T) {
	t.Parallel()

	keychain := &securityKeychain{name: "security", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", errors.New("boom")
	}}
	if _, err := keychain.Get(context.Background(), Service, "providers/openai"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}

	keychain.run = func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", exitError{code: 44}
	}
	if _, err := keychain.Get(context.Background(), Service, "providers/openai"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}
	if err := keychain.Delete(context.Background(), Service, "providers/openai"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete error = %v, want ErrNotFound", err)
	}
}

func TestSecurityKeychainAvailableRequiresTheTool(t *testing.T) {
	t.Parallel()

	keychain := &securityKeychain{name: "artemis-no-such-security-tool", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", nil
	}}
	if err := keychain.Available(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Available error = %v, want ErrUnavailable", err)
	}
}

func TestSecurityKeychainRejectsACorruptItem(t *testing.T) {
	t.Parallel()

	keychain := &securityKeychain{name: "security", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "not base64!\n", "", nil
	}}
	if _, err := keychain.Get(context.Background(), Service, "providers/openai"); err == nil {
		t.Fatal("Get accepted a corrupt keychain item")
	}
}

func TestSecretToolKeychainCommands(t *testing.T) {
	t.Parallel()

	encoded := base64.RawURLEncoding.EncodeToString([]byte(adapterCanary))
	runner := &fakeRunner{out: encoded + "\n"}
	keychain := &secretToolKeychain{name: "secret-tool", run: runner.run}
	ctx := context.Background()

	if err := keychain.Set(ctx, Service, "providers/openai", secret.New(adapterCanary)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	set := runner.calls[0]
	if set.name != "secret-tool" || set.args[0] != "store" {
		t.Fatalf("Set command = %s %v, want secret-tool store", set.name, set.args)
	}
	if strings.Contains(strings.Join(set.args, " "), adapterCanary) || set.stdin != encoded {
		t.Fatalf("Set passed the secret outside stdin: args=%v stdin=%q", set.args, set.stdin)
	}

	got, err := keychain.Get(ctx, Service, "providers/openai")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Value() != adapterCanary {
		t.Error("Get did not decode the stored secret")
	}
	get := runner.calls[1]
	if get.args[0] != "lookup" || strings.Contains(strings.Join(get.args, " "), adapterCanary) {
		t.Fatalf("Get command = %v, want a lookup without the secret", get.args)
	}

	if err := keychain.Delete(ctx, Service, "providers/openai"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	del := runner.calls[2]
	if del.args[0] != "clear" {
		t.Fatalf("Delete command = %v, want clear", del.args)
	}
}

func TestSecretToolKeychainMapsNotFound(t *testing.T) {
	t.Parallel()

	keychain := &secretToolKeychain{name: "secret-tool", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", exitError{code: 1}
	}}
	if _, err := keychain.Get(context.Background(), Service, "providers/openai"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}
	if err := keychain.Delete(context.Background(), Service, "providers/openai"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete error = %v, want ErrNotFound", err)
	}
}

func TestSecretToolKeychainServiceDownIsUnavailable(t *testing.T) {
	t.Parallel()

	const diagnostics = "secret-tool: Cannot autolaunch D-Bus without X11 $DISPLAY"
	keychain := &secretToolKeychain{name: "secret-tool", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", diagnostics, exitError{code: 1}
	}}
	ctx := context.Background()
	if _, err := keychain.Get(ctx, Service, "providers/openai"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get error = %v, want ErrUnavailable", err)
	}
	if err := keychain.Delete(ctx, Service, "providers/openai"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Delete error = %v, want ErrUnavailable", err)
	}
	if err := keychain.probe(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("probe error = %v, want ErrUnavailable", err)
	}
}

func TestSecretToolKeychainProbesTheSecretService(t *testing.T) {
	t.Parallel()

	// Exit 1 without diagnostics is secret-tool's answer for a missing item,
	// which proves the service is reachable.
	reachable := &secretToolKeychain{name: "secret-tool", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", exitError{code: 1}
	}}
	if err := reachable.probe(context.Background()); err != nil {
		t.Fatalf("probe with a reachable service: %v", err)
	}
}

func TestKeychainWriteFailuresAreUnavailable(t *testing.T) {
	t.Parallel()

	security := &securityKeychain{name: "security", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", exitError{code: securityNotFound}
	}}
	if err := security.Set(context.Background(), Service, "providers/openai", secret.New(adapterCanary)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("security Set error = %v, want ErrUnavailable", err)
	}

	secretTool := &secretToolKeychain{name: "secret-tool", run: func(context.Context, string, string, ...string) (string, string, error) {
		return "", "", exitError{code: 1}
	}}
	if err := secretTool.Set(context.Background(), Service, "providers/openai", secret.New(adapterCanary)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("secret-tool Set error = %v, want ErrUnavailable", err)
	}
}

type recordedCall struct {
	name  string
	args  []string
	stdin string
}

type fakeRunner struct {
	calls  []recordedCall
	out    string
	stderr string
	err    error
}

func (f *fakeRunner) run(_ context.Context, stdin, name string, args ...string) (string, string, error) {
	f.calls = append(f.calls, recordedCall{name: name, args: args, stdin: stdin})
	return f.out, f.stderr, f.err
}

type exitError struct{ code int }

func (e exitError) Error() string { return "exit status" }
func (e exitError) ExitCode() int { return e.code }

// securityDumpFixture mirrors real dump-keychain output: item blocks open
// with a keychain line and a class line, attribute values are quoted or
// <NULL>, and items from other services must not leak into the Artemis list.
const securityDumpFixture = `keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: 0x0000000F
attributes:
    0x00000001 <blob>="<key>"
    "acct"<blob>="some-cert-account"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="com.apple.other"
    0x00000008 <blob>=<NULL>
    "acct"<blob>="someone-else"
    "svce"<blob>="com.apple.other"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="artemis"
    0x00000008 <blob>=<NULL>
    "acct"<blob>=<NULL>
    "svce"<blob>="artemis"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="artemis"
    0x00000008 <blob>=<NULL>
    "acct"<blob>="providers/openai"
    "svce"<blob>="artemis"
keychain: "/Users/test/Library/Keychains/login.keychain-db"
version: 512
class: "genp"
attributes:
    0x00000007 <blob>="artemis"
    0x00000008 <blob>=<NULL>
    "acct"<blob>="mcp/github"
    "svce"<blob>="artemis"
`

// TestSecurityKeychainNamesParsesTheDump proves Names lists only the
// generic-password items whose service is the Artemis service, reading
// attributes only.
func TestSecurityKeychainNamesParsesTheDump(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{out: securityDumpFixture}
	keychain := &securityKeychain{name: "security", run: runner.run}
	names, err := keychain.Names(context.Background())
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 2 || names[0] != "providers/openai" || names[1] != "mcp/github" {
		t.Errorf("names = %q, want the two Artemis accounts", names)
	}
	if len(runner.calls) != 1 || runner.calls[0].args[0] != "dump-keychain" {
		t.Errorf("calls = %+v, want one dump-keychain call", runner.calls)
	}
}

func TestSecurityKeychainNamesReportsACommandFailure(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{err: errors.New("boom")}
	keychain := &securityKeychain{name: "security", run: runner.run}
	if _, err := keychain.Names(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Names = %v, want ErrUnavailable", err)
	}
}

// TestKeychainBackendNamesSorts proves the backend dispatch sorts the names
// and the store primes its index with them.
func TestKeychainBackendNamesSorts(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{out: securityDumpFixture}
	backend := &keychainBackend{keychain: &securityKeychain{name: "security", run: runner.run}}
	names, err := backend.Names(context.Background())
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 2 || names[0] != "mcp/github" || names[1] != "providers/openai" {
		t.Errorf("names = %q, want the sorted Artemis accounts", names)
	}
}

// bareKeychain implements only the Keychain interface: a keychain without
// enumeration support.
type bareKeychain struct{}

func (bareKeychain) Available(context.Context) error { return nil }

func (bareKeychain) Get(context.Context, string, string) (secret.Secret, error) {
	return secret.Secret{}, ErrNotFound
}

func (bareKeychain) Set(context.Context, string, string, secret.Secret) error { return nil }

func (bareKeychain) Delete(context.Context, string, string) error { return ErrNotFound }

func TestKeychainBackendNamesWithoutEnumerationFails(t *testing.T) {
	t.Parallel()

	backend := &keychainBackend{keychain: bareKeychain{}}
	if _, err := backend.Names(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Names = %v, want ErrUnavailable", err)
	}
}

// secretToolSearchFixture mirrors secret-tool search --all output: one
// "searchN:" line per item, attributes as "attribute.name = value", and
// items from other services must not leak into the Artemis list.
const secretToolSearchFixture = `search1: /org/freedesktop/secrets/collection/login/11
secret	NOT locked
attribute.service = artemis
attribute.account = providers/openai
attribute.xdg:schema = org.gnome.keyring.NetworkPassword

search2: /org/freedesktop/secrets/collection/session/12
secret	locked
attribute.service = other-service
attribute.account = foreign-account

search3: /org/freedesktop/secrets/collection/login/13
secret	locked
attribute.service = artemis
attribute.account = mcp/github
`

func TestSecretToolKeychainNamesParsesTheSearch(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{out: secretToolSearchFixture}
	keychain := &secretToolKeychain{name: "secret-tool", run: runner.run}
	names, err := keychain.Names(context.Background())
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 2 || names[0] != "providers/openai" || names[1] != "mcp/github" {
		t.Errorf("names = %q, want the two Artemis accounts", names)
	}
	call := runner.calls[0]
	if call.name != "secret-tool" || len(call.args) != 4 ||
		call.args[0] != "search" || call.args[1] != "--all" ||
		call.args[2] != "service" || call.args[3] != "artemis" {
		t.Errorf("command = %s %v, want secret-tool search --all service artemis", call.name, call.args)
	}
	if call.stdin != "" {
		t.Errorf("stdin = %q, want none: search carries no secret", call.stdin)
	}
}

func TestSecretToolKeychainNamesWithoutMatchesIsEmpty(t *testing.T) {
	t.Parallel()

	keychain := &secretToolKeychain{name: "secret-tool", run: (&fakeRunner{err: exitError{code: 1}}).run}
	names, err := keychain.Names(context.Background())
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if len(names) != 0 {
		t.Errorf("names = %q, want none", names)
	}

	keychain = &secretToolKeychain{name: "secret-tool", run: (&fakeRunner{err: exitError{code: 1}, stderr: "service is down"}).run}
	if _, err := keychain.Names(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Names with diagnostics = %v, want ErrUnavailable", err)
	}
}
