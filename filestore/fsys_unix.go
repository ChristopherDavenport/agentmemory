//go:build unix

package filestore

import (
	"io/fs"
	"os"
	"syscall"
)

// openNonblock keeps an open from blocking on a FIFO swapped in for a
// file between the check and the open; a regular file ignores it.
const openNonblock = syscall.O_NONBLOCK

// linkCount returns a file's number of hard links, and whether the
// platform reports one.
func linkCount(info fs.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Nlink), true
}

// ownFile reports whether the file is the user's this process runs as.
func ownFile(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
