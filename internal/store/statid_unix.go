//go:build unix

package store

import (
	"os"
	"syscall"
)

// fileID is what a stat says about a file. A change by another process
// changes at least one field: an atomic rename changes the inode, an append
// changes the size, and a write changes the times.
type fileID struct {
	size  int64
	mtime int64
	ino   uint64
}

func idOf(info os.FileInfo) fileID {
	id := fileID{size: info.Size(), mtime: info.ModTime().UnixNano()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id.ino = uint64(st.Ino)
	}
	return id
}
