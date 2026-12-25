package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpec_PrepareHome(t *testing.T) {
	t.Parallel()

	url := "http://127.0.0.1:5000/model/s"
	tests := []struct {
		spec Spec
		file string
		want string
	}{
		{spec: claudeSpec(), file: "settings.json", want: `"ANTHROPIC_BASE_URL": "` + url + `"`},
		{spec: codexSpec(), file: "config.toml", want: `base_url = "` + url + `"`},
		{spec: geminiSpec(), file: filepath.Join(".gemini", "settings.json"), want: `"selectedType": "gemini-api-key"`},
	}

	for _, tt := range tests {
		t.Run(tt.spec.ID, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, tt.file)
			assert.Equal(t, []string{tt.file}, tt.spec.OwnedFiles())

			require.NoError(t, tt.spec.PrepareHome(home, url, "model", Prefs{}))
			require.NoError(t, os.WriteFile(path, []byte(`{"hooks":{}}`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(home, "state.json"), []byte("kept"), 0o600))
			require.NoError(t, tt.spec.PrepareHome(home, url, "model", Prefs{}))

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(data), tt.want)
			assert.NotContains(t, string(data), "hooks")
			assert.NotContains(t, string(data), "disableBypassPermissionsMode")
			assert.FileExists(t, filepath.Join(home, "state.json"))

			if runtime.GOOS == "windows" {
				return
			}
			outside := filepath.Join(t.TempDir(), "outside")
			require.NoError(t, os.WriteFile(outside, []byte("outside"), 0o600))
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Symlink(outside, path))

			require.NoError(t, tt.spec.PrepareHome(home, url, "model", Prefs{}))
			info, err := os.Lstat(path)
			require.NoError(t, err)
			assert.True(t, info.Mode().IsRegular())
			data, err = os.ReadFile(outside)
			require.NoError(t, err)
			assert.Equal(t, "outside", string(data))

			parent := filepath.Dir(tt.file)
			if parent == "." {
				return
			}
			outsideDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(outsideDir, filepath.Base(tt.file)), []byte("outside"), 0o600))
			require.NoError(t, os.RemoveAll(filepath.Join(home, parent)))
			require.NoError(t, os.Symlink(outsideDir, filepath.Join(home, parent)))

			require.NoError(t, tt.spec.PrepareHome(home, url, "model", Prefs{}))
			info, err = os.Lstat(filepath.Join(home, parent))
			require.NoError(t, err)
			assert.True(t, info.IsDir())
			data, err = os.ReadFile(filepath.Join(outsideDir, filepath.Base(tt.file)))
			require.NoError(t, err)
			assert.Equal(t, "outside", string(data))
		})
	}
}
