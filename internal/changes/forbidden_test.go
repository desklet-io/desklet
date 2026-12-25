package changes

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestForbidden(t *testing.T) {
	tests := []struct {
		change Change
		want   bool
	}{
		{Change{Path: ".GIT/config", NewMode: "100644"}, true},
		{Change{Path: "lib/.Git/hooks/pre-commit", NewMode: "100755"}, true},
		{Change{Path: ".git\u200c/config", NewMode: "100644"}, true},
		{Change{Path: "GIT~1/config", NewMode: "100644"}, true},
		{Change{Path: ".desklet./review.toml", NewMode: "100644"}, true},
		{Change{Path: ".gitmodules", OldMode: "100644"}, true},
		{Change{Path: ".lfsconfig", NewMode: "100644"}, true},
		{Change{Path: "sub/.LFSConfig", OldMode: "100644"}, true},
		{Change{Path: "vendor/lib", NewMode: modeGitlink}, true},
		{Change{Path: ".github/workflows/ci.yml", NewMode: "100644"}, false},
		{Change{Path: "src/git.go", NewMode: "100644"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.change.Path, func(t *testing.T) {
			assert.Equal(t, tc.want, Forbidden([]Change{tc.change}) != "")
		})
	}
}
