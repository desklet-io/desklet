//go:build !darwin && !linux

package changes

import "io/fs"

func ctime(fs.FileInfo) int64 { return 0 }

func fileID(fs.FileInfo) (dev, ino uint64) { return 0, 0 }
