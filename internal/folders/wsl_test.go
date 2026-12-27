package folders

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOnWindowsDrive(t *testing.T) {
	for path, want := range map[string]bool{
		"/mnt/c":                      true,
		"/mnt/c/Windows/System32":     true,
		"/mnt/d/tools":                true,
		"/mnt/data/bin":               false,
		"/mnt":                        false,
		"/home/me/mnt/c/bin":          false,
		"/usr/lib/wsl/lib":            false,
		"/home/me/.local/bin/desklet": false,
	} {
		assert.Equal(t, want, OnWindowsDrive(path), path)
	}
}
