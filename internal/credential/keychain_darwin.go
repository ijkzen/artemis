//go:build darwin

package credential

// platformKeychain returns the macOS keychain driven through /usr/bin/security.
func platformKeychain() Keychain {
	return &securityKeychain{name: "security", run: runCommand}
}
