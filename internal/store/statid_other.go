//go:build !unix

package store

import "os"

// fileID is what a stat says about a file: the size and the time.
type fileID struct {
	size  int64
	mtime int64
}

func idOf(info os.FileInfo) fileID {
	return fileID{size: info.Size(), mtime: info.ModTime().UnixNano()}
}
