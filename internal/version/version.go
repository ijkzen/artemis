// Package version carries the build version injected at link time.
package version

// Version is the application build version. Release builds override it with
// -ldflags "-X github.com/ijkzen/artemis/internal/version.Version=<version>".
var Version = "0.0.0-dev"
