//go:build unix

package pathjail

import (
	"io/fs"
	"syscall"
)

// processUmask is captured once during package initialization, while the
// process is still single-threaded. Reading it later through syscall.Umask
// would have to mutate process-wide state and race concurrent file creation.
var processUmask = func() fs.FileMode {
	mask := syscall.Umask(0)
	syscall.Umask(mask)
	return fs.FileMode(mask)
}()

// CreateMode is the mode a newly created file receives: 0666 with the
// process umask applied, matching what an unadorned create would produce.
func CreateMode() fs.FileMode {
	return 0o666 &^ processUmask
}
