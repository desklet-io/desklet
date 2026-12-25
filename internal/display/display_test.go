package display

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportPath(t *testing.T) {
	root := string(filepath.Separator)
	home := filepath.Join(root, "Users", "ann")
	assert.Equal(t, "~/sites/landing", ReportPath(home, filepath.Join(home, "sites", "landing")))
	assert.Equal(t, filepath.Join(root, "srv", "app"), ReportPath(home, filepath.Join(root, "srv", "app")))
	assert.Equal(t, filepath.Join(root, "Users", "anna"), ReportPath(home, filepath.Join(root, "Users", "anna")))

	target := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(target, "proj"), 0o755))
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(link, "proj"))
	require.NoError(t, err)
	assert.Equal(t, "~/proj", ReportPath(link, resolved), "a folder stored resolved must not reveal a symlinked home")
}
