// Package version carries the build version injected at link time.
package version

import (
	"strconv"
	"strings"
)

// Version is the application build version. Release builds override it with
// -ldflags "-X github.com/ijkzen/artemis/internal/version.Version=<version>".
var Version = "0.0.0-dev"

// AtLeast reports whether candidate >= minimum for dotted numeric versions.
// Pre-release and build suffixes are ignored, and malformed input fails
// closed, so a client that cannot parse its own version refuses a server
// rather than connecting blind.
func AtLeast(candidate, minimum string) bool {
	c, ok := parse(candidate)
	if !ok {
		return false
	}
	m, ok := parse(minimum)
	if !ok {
		return false
	}
	for i := range c {
		if c[i] != m[i] {
			return c[i] > m[i]
		}
	}
	return true
}

func parse(v string) ([3]int, bool) {
	var parts [3]int
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return parts, false
	}
	fields := strings.Split(v, ".")
	if len(fields) > len(parts) {
		return parts, false
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}
