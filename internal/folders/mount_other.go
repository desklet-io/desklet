//go:build !windows

package folders

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

func mountRoot(path string) bool {
	var st, parent unix.Stat_t
	if unix.Stat(path, &st) != nil || unix.Stat(filepath.Dir(path), &parent) != nil {
		return false
	}
	return st.Dev != parent.Dev
}
