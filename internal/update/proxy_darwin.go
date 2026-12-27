//go:build darwin

package update

import (
	"context"
	"os/exec"
)

// platformProxyLookup queries macOS SystemConfiguration through scutil.
// Reading the CLI output avoids cgo (release builds use CGO_ENABLED=0) while
// honoring whatever network service or manual proxy the user configured.
func platformProxyLookup() systemProxyLookup {
	return func(ctx context.Context) ([]byte, error) {
		return exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	}
}
