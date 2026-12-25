//go:build release

package desklet

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackages_Snapshot(t *testing.T) {
	entries, err := os.ReadDir("dist")
	require.NoError(t, err, "run make release-snapshot first")

	raw, err := os.ReadFile(filepath.Join("dist", "checksums.txt"))
	require.NoError(t, err)
	sums := map[string]string{}
	for l := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(l)
		require.Len(t, fields, 2, l)
		sums[fields[1]] = fields[0]
	}

	for _, e := range entries {
		assert.NotContains(t, e.Name(), "~", "GitHub renames ~ on upload, so checksums.txt would name a missing file")
	}

	raw, err = os.ReadFile(filepath.Join("dist", "artifacts.json"))
	require.NoError(t, err)
	var artifacts []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Extra struct {
			Platforms []string `json:"Platforms"`
		} `json:"extra"`
	}
	require.NoError(t, json.Unmarshal(raw, &artifacts))

	var archives int
	packages := map[string]bool{}
	images := map[string]bool{}
	for _, a := range artifacts {
		switch a.Type {
		case "Archive":
			archives++
		case "Linux Package":
			packages[a.Name] = true
		case "Docker Image":
			if strings.HasPrefix(a.Name, "ghcr.io/desklet-io/desklet:") {
				for _, p := range a.Extra.Platforms {
					images[p] = true
				}
			}
			continue
		default:
			continue
		}
		assert.Contains(t, sums, a.Name, "%s is not in checksums.txt, so it gets no provenance", a.Name)
	}
	assert.Equal(t, 6, archives, "the provenance job extracts one binary per archive")

	for _, arch := range []string{"amd64", "arm64"} {
		for _, ext := range []string{".deb", ".rpm"} {
			var found bool
			for name := range packages {
				found = found || strings.HasSuffix(name, "_linux_"+arch+ext)
			}
			assert.True(t, found, "no linux %s %s package in dist", arch, ext)
		}
	}

	t.Run("the host image is built for both linux CPUs", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"linux/amd64": true, "linux/arm64": true}, images)
	})

	t.Run("the cask leaves the quarantine attribute to gatekeeper", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("dist", "homebrew", "Casks", "desklet.rb"))
		require.NoError(t, err)
		for _, s := range []string{"postflight_steps", "xattr", "quarantine"} {
			assert.NotContains(t, string(raw), s)
		}
	})

	t.Run("the linux archive and the cask install the completions and the man page", func(t *testing.T) {
		archives, err := filepath.Glob(filepath.Join("dist", "desklet_*_linux_amd64.tar.gz"))
		require.NoError(t, err)
		require.Len(t, archives, 1)
		names := tarNames(t, archives[0])
		for _, want := range []string{"completions/desklet.bash", "completions/desklet.zsh", "completions/desklet.fish",
			"manpages/desklet.1.gz"} {
			assert.Contains(t, names, want)
		}

		raw, err := os.ReadFile(filepath.Join("dist", "homebrew", "Casks", "desklet.rb"))
		require.NoError(t, err)
		for _, s := range []string{"bash_completion", "zsh_completion", "fish_completion", "manpage", "zap"} {
			assert.Contains(t, string(raw), s)
		}
	})

	t.Run("scoop and winget install both windows zips", func(t *testing.T) {
		zips := map[string]string{}
		for name, sum := range sums {
			if strings.Contains(name, "_windows_") && strings.HasSuffix(name, ".zip") {
				zips[name] = sum
			}
		}
		require.Len(t, zips, 2)

		raw, err := os.ReadFile(filepath.Join("dist", "scoop", "desklet.json"))
		require.NoError(t, err)
		var scoop struct {
			Architecture map[string]struct {
				URL  string   `json:"url"`
				Bin  []string `json:"bin"`
				Hash string   `json:"hash"`
			} `json:"architecture"`
		}
		require.NoError(t, json.Unmarshal(raw, &scoop))
		require.Len(t, scoop.Architecture, 2)
		for arch, a := range scoop.Architecture {
			name := a.URL[strings.LastIndex(a.URL, "/")+1:]
			assert.Equal(t, zips[name], a.Hash, "scoop %s", arch)
			assert.Equal(t, []string{"desklet.exe"}, a.Bin, "scoop %s", arch)
		}

		installers, err := filepath.Glob(filepath.Join("dist", "winget", "manifests", "d", "Desklet", "Desklet", "*",
			"Desklet.Desklet.installer.yaml"))
		require.NoError(t, err)
		require.Len(t, installers, 1)
		raw, err = os.ReadFile(installers[0])
		require.NoError(t, err)
		installer := string(raw)
		assert.Contains(t, installer, "PackageIdentifier: Desklet.Desklet")
		assert.Equal(t, 2, strings.Count(installer, "NestedInstallerType: portable"))
		assert.Equal(t, 2, strings.Count(installer, "PortableCommandAlias: desklet\n"))
		for name, sum := range zips {
			assert.Contains(t, installer, "/"+name+"\n    InstallerSha256: "+sum, "winget %s", name)
		}
	})
}

func tarNames(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	require.NoError(t, err)

	var names []string
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return names
		}
		require.NoError(t, err)
		names = append(names, h.Name)
	}
}
