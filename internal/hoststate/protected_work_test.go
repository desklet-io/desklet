package hoststate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_ProtectedWorkIn(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	root := t.TempDir()
	folder, gone := filepath.Join(root, "folder"), filepath.Join(root, "gone")
	for _, p := range []string{filepath.Join(folder, "sub"), filepath.Join(root, "other"), gone} {
		require.NoError(t, os.MkdirAll(p, 0o700))
	}
	require.NoError(t, d.MarkProtectedWork(gone))
	require.NoError(t, os.Remove(gone))
	require.NoError(t, d.MarkProtectedWork(folder))
	require.NoError(t, os.Mkdir(gone, 0o700))

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "the folder itself", path: folder, want: true},
		{name: "a folder inside it", path: filepath.Join(folder, "sub"), want: true},
		{name: "the folder above it", path: root},
		{name: "a folder beside it", path: filepath.Join(root, "other")},
		{name: "a folder made again after its copy was removed", path: gone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := d.ProtectedWorkIn(tt.path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
