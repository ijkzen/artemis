//go:build !unix

package tool

import "os"

// identityOf reads the platform file identity for the read tracker. Windows
// exposes no stable file index through os.FileInfo, so size and mtime stand
// in; the tracker is advisory, not a security boundary.
func identityOf(info os.FileInfo) Identity {
	return Identity{Size: info.Size(), ModNs: info.ModTime().UnixNano()}
}
