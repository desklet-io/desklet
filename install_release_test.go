//go:build release

package desklet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstall_Snapshot(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("dist", "metadata.json"))
	require.NoError(t, err, "run make release-snapshot first")
	var meta struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &meta))
	require.NotEmpty(t, meta.Version)

	prefix := "/download/v" + meta.Version + "/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, prefix)
		if name == r.URL.Path || strings.Contains(name, "/") {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join("dist", name))
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()

	out, err := runInstall(t, srv.URL, meta.Version, dir)
	require.NoError(t, err, out)

	ver, err := exec.Command(filepath.Join(dir, "desklet"), "--version").Output()
	require.NoError(t, err)
	assert.Equal(t, "desklet "+meta.Version+"\n", string(ver))

	setup, err := installCmd(t, []string{"setup", "codex"}, srv.URL, "", dir).CombinedOutput()
	require.NoError(t, err, string(setup))
	assert.NotContains(t, string(setup), "Downloading", "the installed desklet knows setup")
	assert.Contains(t, string(setup), `"`+dir+`/desklet" setup codex`)
}
