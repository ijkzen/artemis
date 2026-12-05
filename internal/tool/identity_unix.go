//go:build unix

package tool

import (
	"os"
	"syscall"
)

// identityOf reads the platform file identity for the read tracker.
func identityOf(info os.FileInfo) Identity {
	identity := Identity{Size: info.Size(), ModNs: info.ModTime().UnixNano()}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		identity.Device = uint64(stat.Dev)
		identity.Inode = uint64(stat.Ino)
	}
	return identity
}
