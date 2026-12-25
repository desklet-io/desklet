//go:build release

package desklet

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReproducible_Snapshot(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("dist", "metadata.json"))
	require.NoError(t, err, "run make release-snapshot first")
	var meta struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &meta))
	require.NotEmpty(t, meta.Version)

	raw, err = os.ReadFile(filepath.Join("dist", "artifacts.json"))
	require.NoError(t, err)
	var artifacts []struct {
		Type   string `json:"type"`
		Path   string `json:"path"`
		Goos   string `json:"goos"`
		Goarch string `json:"goarch"`
	}
	require.NoError(t, json.Unmarshal(raw, &artifacts))

	line := rebuildLine(t)
	env := rebuildEnv(t)

	var built int
	for _, a := range artifacts {
		if a.Type != "Binary" {
			continue
		}
		built++

		t.Run(a.Goos+"_"+a.Goarch, func(t *testing.T) {
			info, err := buildinfo.ReadFile(a.Path)
			require.NoError(t, err)

			out := filepath.Join(t.TempDir(), "desklet")
			cmdLine := strings.NewReplacer(
				"go1.27.5", info.GoVersion,
				"GOOS=linux", "GOOS="+a.Goos,
				"GOARCH=amd64", "GOARCH="+a.Goarch,
				"X.Y.Z", meta.Version,
				"../desklet-rebuilt", out,
			).Replace(line)

			cmd := exec.Command("sh", "-c", cmdLine)
			cmd.Env = env
			res, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s\n%s", cmdLine, res)

			assert.Equal(t, fileSHA256(t, a.Path), fileSHA256(t, out), "%s differs from the rebuild by\n%s", a.Path, cmdLine)
		})
	}
	assert.Equal(t, 6, built)
}

func rebuildLine(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("docs", "verifying.md"))
	require.NoError(t, err)

	for l := range strings.SplitSeq(string(raw), "\n") {
		if strings.Contains(l, "go build -trimpath") {
			if !strings.Contains(l, "-o ../desklet-rebuilt") {
				require.FailNow(t, "the docs/verifying.md rebuild line does not write to ../desklet-rebuilt", l)
			}
			return l
		}
	}
	require.FailNow(t, "docs/verifying.md has no line with go build -trimpath")
	return ""
}

func rebuildEnv(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output()
	require.NoError(t, err)
	vals := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Len(t, vals, 3)

	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"GOCACHE=" + vals[0],
		"GOMODCACHE=" + vals[1],
		"GOPATH=" + vals[2],
	}
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
