//go:build unix

package api

import (
	"os"
	"syscall"
)

// fileID is the inode of a regular file; 0 for everything else.
func fileID(path string) uint64 {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}
