package folders

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDiskGone(t *testing.T) {
	t.Parallel()

	there := []string{"/", "/Volumes", "/Volumes/Work", "/media", "/media/ann", "/mnt", "/home", "/home/ann"}
	for path, want := range map[string]bool{
		"/Volumes/Backup/app":      true,
		"/Volumes/Backup/code/app": true,
		"/media/ann/usb/app":       true,
		"/mnt/data/app":            true,
		"/Volumes/Work/app":        false,
		"/home/ann/app":            false,
		"/home/ann/code/app":       false,
	} {
		got := diskGone(path, func(p string) bool { return slices.Contains(there, filepath.ToSlash(p)) })
		assert.Equal(t, want, got, path)
	}
}
