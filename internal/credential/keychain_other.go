//go:build !darwin && !linux && !windows

package credential

import (
	"context"
	"fmt"

	"github.com/ijkzen/artemis/internal/secret"
)

// platformKeychain reports that this platform has no OS keychain.
func platformKeychain() Keychain { return unavailableKeychain{} }

// unavailableKeychain is the backend on a platform without one.
type unavailableKeychain struct{}

// Available implements Keychain.
func (unavailableKeychain) Available(context.Context) error {
	return fmt.Errorf("%w: no keychain on this platform", ErrUnavailable)
}

// Get implements Keychain.
func (unavailableKeychain) Get(context.Context, string, string) (secret.Secret, error) {
	return secret.Secret{}, fmt.Errorf("%w: no keychain on this platform", ErrUnavailable)
}

// Set implements Keychain.
func (unavailableKeychain) Set(context.Context, string, string, secret.Secret) error {
	return fmt.Errorf("%w: no keychain on this platform", ErrUnavailable)
}

// Delete implements Keychain.
func (unavailableKeychain) Delete(context.Context, string, string) error {
	return fmt.Errorf("%w: no keychain on this platform", ErrUnavailable)
}
