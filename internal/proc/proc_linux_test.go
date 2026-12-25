package proc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcsIn(t *testing.T) {
	stat := []byte("7 (sh) S 1 7 7 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0")
	tests := []struct {
		name    string
		entry   func(t *testing.T, dir string)
		wantErr bool
	}{
		{name: "a process that ended while listed is skipped", entry: func(t *testing.T, dir string) {
			require.NoError(t, os.Mkdir(filepath.Join(dir, "8"), 0o700))
		}},
		{name: "an entry that cannot be read fails the listing", wantErr: true, entry: func(t *testing.T, dir string) {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "8", "stat"), 0o700))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "7"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "7", "stat"), stat, 0o600))
			tc.entry(t, dir)

			ps, err := procsIn(dir)
			if tc.wantErr {
				require.Error(t, err, "a run listed without one of its processes is not stopped")
				return
			}
			require.NoError(t, err)
			require.Len(t, ps, 1)
			assert.Equal(t, 7, ps[0].pid)
		})
	}
}
