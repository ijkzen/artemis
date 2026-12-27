//go:build !darwin

package update

// platformProxyLookup returns nil outside macOS: Linux servers and Android
// follow explicit *_PROXY / NO_PROXY environment variables only.
func platformProxyLookup() systemProxyLookup {
	return nil
}
