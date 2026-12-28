package folders

import (
	"os"
	"path/filepath"
	"slices"
)

var diskParents = []string{"/Volumes", "/media", "/run/media", "/mnt"}

// DiskGone tells a missing folder on an unplugged disk from a deleted one
func DiskGone(path string) bool {
	return diskGone(path, func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	})
}

func diskGone(path string, exists func(string) bool) bool {
	dir := filepath.Dir(path)
	for !exists(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}

	dir = filepath.ToSlash(dir)
	return slices.Contains(diskParents, dir) || slices.Contains(diskParents[1:3], filepath.ToSlash(filepath.Dir(dir)))
}
