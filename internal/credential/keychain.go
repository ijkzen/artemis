package credential

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/secret"
)

// Keychain is the platform secret service. A credential is one generic-password
// item keyed by the Artemis service and the credential name.
type Keychain interface {
	// Available reports whether the platform keychain can be used at all.
	Available(ctx context.Context) error
	Get(ctx context.Context, service, account string) (secret.Secret, error)
	Set(ctx context.Context, service, account string, value secret.Secret) error
	Delete(ctx context.Context, service, account string) error
}

// keychainEnumerator is implemented by keychains that can list the Artemis
// items they hold. Enumeration reads item attributes only; it never reads a
// secret value.
type keychainEnumerator interface {
	Names(ctx context.Context) ([]string, error)
}

// keychainBackend adapts a Keychain to a Backend.
type keychainBackend struct {
	keychain Keychain
}

// Names lists the Artemis credential names this keychain holds. A platform
// keychain that cannot enumerate reports ErrUnavailable, and the store keeps
// filling its known index on use.
func (b *keychainBackend) Names(ctx context.Context) ([]string, error) {
	lister, ok := b.keychain.(keychainEnumerator)
	if !ok {
		return nil, fmt.Errorf("%w: keychain cannot enumerate its items", ErrUnavailable)
	}
	names, err := lister.Names(ctx)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

// Get implements Backend.
func (b *keychainBackend) Get(ctx context.Context, name string) (secret.Secret, error) {
	return b.keychain.Get(ctx, Service, name)
}

// Set implements Backend.
func (b *keychainBackend) Set(ctx context.Context, name string, value secret.Secret) error {
	return b.keychain.Set(ctx, Service, name, value)
}

// Delete implements Backend.
func (b *keychainBackend) Delete(ctx context.Context, name string) error {
	return b.keychain.Delete(ctx, Service, name)
}

// commandRunner runs one secret-service command. stdin carries the script or
// secret so it never appears in the process arguments. stderr is returned
// separately because secret-tool reports both a missing item and a broken
// Secret Service with exit status 1.
type commandRunner func(ctx context.Context, stdin, name string, args ...string) (stdout, stderr string, err error)

func runCommand(ctx context.Context, stdin, name string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.Output()
	var stderr string
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		stderr = string(exitErr.Stderr)
	}
	return string(out), stderr, err
}

// encodeValue base64url-encodes a value so it can pass through an interactive
// security command or secret-tool's stdin without any metacharacter handling.
func encodeValue(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func decodeValue(encoded string) (secret.Secret, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("%w: corrupt keychain item", ErrUnavailable)
	}
	return secret.New(string(raw)), nil
}

func exitCode(err error) int {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// securityKeychain is the macOS keychain, driven through /usr/bin/security's
// interactive mode so a value travels on stdin rather than in argv.
type securityKeychain struct {
	name string
	run  commandRunner
}

// securityNotFound is errSecItemNotFound.
const securityNotFound = 44

// Available implements Keychain.
func (k *securityKeychain) Available(ctx context.Context) error {
	if _, err := exec.LookPath(k.name); err != nil {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	if _, _, err := k.run(ctx, "", k.name, "list-keychains"); err != nil {
		return fmt.Errorf("%w: %s is not usable: %v", ErrUnavailable, k.name, err)
	}
	return nil
}

// Get implements Keychain.
func (k *securityKeychain) Get(ctx context.Context, service, account string) (secret.Secret, error) {
	script := fmt.Sprintf("find-generic-password -a %s -s %s -w\n", account, service)
	out, _, err := k.run(ctx, script, k.name, "-i")
	if err != nil {
		return secret.Secret{}, k.notFoundOrUnavailable(err)
	}
	encoded := strings.TrimRight(out, "\r\n")
	if encoded == "" {
		return secret.Secret{}, ErrNotFound
	}
	return decodeValue(encoded)
}

// Set implements Keychain.
func (k *securityKeychain) Set(ctx context.Context, service, account string, value secret.Secret) error {
	script := fmt.Sprintf("add-generic-password -U -a %s -s %s -w %s\n",
		account, service, encodeValue(value.Value()))
	if _, _, err := k.run(ctx, script, k.name, "-i"); err != nil {
		return k.unavailable(err)
	}
	return nil
}

// Delete implements Keychain.
func (k *securityKeychain) Delete(ctx context.Context, service, account string) error {
	script := fmt.Sprintf("delete-generic-password -a %s -s %s\n", account, service)
	if _, _, err := k.run(ctx, script, k.name, "-i"); err != nil {
		return k.notFoundOrUnavailable(err)
	}
	return nil
}

// Names implements keychainEnumerator. It lists the account names of the
// generic-password items whose service is the Artemis service. dump-keychain
// without -d prints item attributes only; it never prints secret data.
func (k *securityKeychain) Names(ctx context.Context) ([]string, error) {
	out, _, err := k.run(ctx, "", k.name, "dump-keychain")
	if err != nil {
		return nil, fmt.Errorf("%w: %s dump failed: %v", ErrUnavailable, k.name, err)
	}
	return parseSecurityDump(out), nil
}

// parseSecurityDump extracts the "acct" values of the genp items whose "svce"
// is the Artemis service. An item block opens with a class line and closes at
// the next one.
func parseSecurityDump(out string) []string {
	var names []string
	class, service, account := "", "", ""
	flush := func() {
		if class == "genp" && service == Service && account != "" {
			names = append(names, account)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "class:"):
			flush()
			class = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "class:")), `"`)
			service, account = "", ""
		case strings.Contains(line, `"svce"<blob>=`):
			service = quotedDumpValue(line)
		case strings.Contains(line, `"acct"<blob>=`):
			account = quotedDumpValue(line)
		}
	}
	flush()
	return names
}

// quotedDumpValue reads the quoted value of a dump-keychain attribute line
// such as `"acct"<blob>="providers/openai"`. A <NULL> or a raw hex value
// without a quoted form reads as empty.
func quotedDumpValue(line string) string {
	at := strings.LastIndexByte(line, '=')
	if at < 0 {
		return ""
	}
	value := line[at+1:]
	if len(value) < 2 || value[0] != '"' {
		return ""
	}
	value = value[1:]
	end := strings.LastIndexByte(value, '"')
	if end < 0 {
		return ""
	}
	return value[:end]
}

// notFoundOrUnavailable classifies a read or delete failure. A write failure
// must never be reported as a missing item.
func (k *securityKeychain) notFoundOrUnavailable(err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	if exitCode(err) == securityNotFound {
		return ErrNotFound
	}
	return fmt.Errorf("%w: %s command failed: %v", ErrUnavailable, k.name, err)
}

func (k *securityKeychain) unavailable(err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	return fmt.Errorf("%w: %s command failed: %v", ErrUnavailable, k.name, err)
}

// secretToolKeychain is the Linux Secret Service, driven through secret-tool.
// The secret travels on stdin for store and is read from stdout for lookup.
type secretToolKeychain struct {
	name string
	run  commandRunner
}

// Available implements Keychain. Finding the binary is not enough: the Secret
// Service must answer, or ModeAuto would pick a keychain that cannot store a
// credential and never try the age fallback.
func (k *secretToolKeychain) Available(ctx context.Context) error {
	if _, err := exec.LookPath(k.name); err != nil {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	return k.probe(ctx)
}

// probe asks the Secret Service for a key that is never stored. A normal
// "no such item" answer (exit 1 with no diagnostics) proves the service is
// reachable; a missing binary or an error with diagnostics means it cannot
// be used.
func (k *secretToolKeychain) probe(ctx context.Context) error {
	_, stderr, err := k.run(ctx, "", k.name, "lookup", "service", Service, "account", "artemis-availability")
	switch {
	case err == nil:
		return nil
	case errors.Is(err, exec.ErrNotFound):
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	case exitCode(err) == 1 && strings.TrimSpace(stderr) == "":
		return nil
	default:
		return fmt.Errorf("%w: %s is not usable: %v", ErrUnavailable, k.name, err)
	}
}

// Get implements Keychain.
func (k *secretToolKeychain) Get(ctx context.Context, service, account string) (secret.Secret, error) {
	out, stderr, err := k.run(ctx, "", k.name, "lookup", "service", service, "account", account)
	if err != nil {
		return secret.Secret{}, k.notFoundOrUnavailable(err, stderr)
	}
	encoded := strings.TrimRight(out, "\r\n")
	if encoded == "" {
		return secret.Secret{}, ErrNotFound
	}
	return decodeValue(encoded)
}

// Set implements Keychain.
func (k *secretToolKeychain) Set(ctx context.Context, service, account string, value secret.Secret) error {
	_, _, err := k.run(ctx, encodeValue(value.Value()), k.name,
		"store", "--label=Artemis", "service", service, "account", account)
	if err != nil {
		return k.unavailable(err)
	}
	return nil
}

// Delete implements Keychain.
func (k *secretToolKeychain) Delete(ctx context.Context, service, account string) error {
	_, stderr, err := k.run(ctx, "", k.name, "clear", "service", service, "account", account)
	if err != nil {
		return k.notFoundOrUnavailable(err, stderr)
	}
	return nil
}

// Names implements keychainEnumerator. It lists the account names of the
// items whose service attribute is the Artemis service. secret-tool search
// prints item attributes only; it never prints a secret.
func (k *secretToolKeychain) Names(ctx context.Context) ([]string, error) {
	out, stderr, err := k.run(ctx, "", k.name, "search", "--all", "service", Service)
	if err != nil {
		// An exit of 1 with no diagnostics means no items match, as with
		// lookup in Available.
		if exitCode(err) == 1 && strings.TrimSpace(stderr) == "" {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s search failed: %v", ErrUnavailable, k.name, err)
	}
	return parseSecretToolSearch(out), nil
}

// parseSecretToolSearch extracts the "attribute.account" values of the search
// blocks whose "attribute.service" is the Artemis service. A block opens with
// each "searchN:" line.
func parseSecretToolSearch(out string) []string {
	var names []string
	service, account := "", ""
	flush := func() {
		if service == Service && account != "" {
			names = append(names, account)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "search") && strings.Contains(line, ":") {
			flush()
			service, account = "", ""
			continue
		}
		attribute, value, ok := strings.Cut(line, " = ")
		if !ok || !strings.HasPrefix(attribute, "attribute.") {
			continue
		}
		switch strings.TrimPrefix(attribute, "attribute.") {
		case "service":
			service = strings.TrimSpace(value)
		case "account":
			account = strings.TrimSpace(value)
		}
	}
	flush()
	return names
}

// notFoundOrUnavailable classifies a read or delete failure. secret-tool exits
// 1 both for a missing item (no diagnostics) and for a service that is not
// running (diagnostics on stderr); only the first is a 404.
func (k *secretToolKeychain) notFoundOrUnavailable(err error, stderr string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	if exitCode(err) == 1 {
		if strings.TrimSpace(stderr) == "" {
			return ErrNotFound
		}
		return fmt.Errorf("%w: %s is not usable: %v", ErrUnavailable, k.name, err)
	}
	return fmt.Errorf("%w: %s command failed: %v", ErrUnavailable, k.name, err)
}

func (k *secretToolKeychain) unavailable(err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w: %s is not installed", ErrUnavailable, k.name)
	}
	return fmt.Errorf("%w: %s command failed: %v", ErrUnavailable, k.name, err)
}
