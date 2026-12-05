//go:build linux

package credential

// platformKeychain returns the Secret Service backend driven through
// secret-tool.
func platformKeychain() Keychain {
	return &secretToolKeychain{name: "secret-tool", run: runCommand}
}
