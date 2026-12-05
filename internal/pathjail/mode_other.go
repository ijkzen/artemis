//go:build !unix

package pathjail

import "io/fs"

// CreateMode is the mode a newly created file receives. Windows has no
// umask; the mode is advisory there.
func CreateMode() fs.FileMode {
	return 0o666
}
