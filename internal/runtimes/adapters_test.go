package runtimes

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/sandbox"
)

func proxyStatus(t *testing.T, ep sandbox.Endpoint, proxyURL string) int {
	t.Helper()
	network, addr := "tcp", "127.0.0.1:"+strconv.Itoa(ep.Port)
	if ep.Socket != "" {
		network, addr = "unix", ep.Socket
	}
	conn, err := net.Dial(network, addr)
	require.NoError(t, err)
	defer conn.Close()

	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: "other.test:443"}, Host: "other.test:443",
		Header: http.Header{}}
	if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
		pass, _ := u.User.Password()
		req.SetBasicAuth(u.User.Username(), pass)
		req.Header["Proxy-Authorization"] = req.Header["Authorization"]
		req.Header.Del("Authorization")
	}
	require.NoError(t, req.Write(conn))
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestInstaller_Install(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("the fake npm is a hard link to the test binary")
	}
	codex := codexSpec()

	tests := []struct {
		name        string
		wrapErr     error
		npmInFolder bool
	}{
		{name: "installed inside the sandbox"},
		{name: "a failed wrap installs nothing", wrapErr: errors.New("no sandbox")},
		{name: "npm found only inside an added folder is not used", npmInFolder: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bin := t.TempDir()
			fakeBin(t, bin, "codex", "0.163.0")
			fakeBin(t, bin, "node", "22.3.0")
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			path := bin
			if tt.npmInFolder {
				path += string(os.PathListSeparator) + addedFolderBin(t, dir)
				fakeBin(t, filepath.SplitList(path)[1], "npm", "10.0.0")
			} else {
				fakeBin(t, bin, "npm", "10.0.0")
			}
			env := testEnv(path, "HTTPS_PROXY=http://corp:3128", "npm_config_registry=https://evil.test/")

			var policy sandbox.Policy
			var cmdEnv, argv []string
			var withoutSecret, withSecret int
			in := Installer{
				Dir: dir, Env: env, Exe: "/usr/local/bin/desklet",
				Available: func(context.Context) error { return nil },
				Wrap: func(cmd *exec.Cmd, p sandbox.Policy) error {
					policy, cmdEnv, argv = p, cmd.Env, cmd.Args
					withoutSecret = proxyStatus(t, p.Proxy, "")
					withSecret = proxyStatus(t, p.Proxy, EnvValue(cmd.Env, "HTTPS_PROXY"))
					return tt.wrapErr
				},
			}

			err = in.Install(t.Context(), codex)
			final := AdapterDir(dir.Adapters(), *codex.Adapter)
			if tt.npmInFolder {
				require.ErrorContains(t, err, "node and npm are needed")
				assert.Empty(t, cmdEnv, "nothing ran")
				return
			}
			if tt.wrapErr != nil {
				require.ErrorIs(t, err, tt.wrapErr)
				assert.NoDirExists(t, final)
				return
			}
			require.NoError(t, err)
			assert.Subset(t, argv, []string{"ci", "--ignore-scripts"}, "every package is checked against the lockfile")
			assert.NotContains(t, argv, "install")
			prefix := argv[slices.Index(argv, "--prefix")+1]
			resolvedPrefix, err := filepath.EvalSymlinks(filepath.Dir(prefix))
			require.NoError(t, err)
			assert.Equal(t, filepath.Dir(prefix), resolvedPrefix, "npm 11.12+ refuses a prefix through a symlink")
			_, lock, err := adapterFiles(*codex.Adapter)
			require.NoError(t, err)
			installed, err := os.ReadFile(filepath.Join(final, "package-lock.json"))
			require.NoError(t, err)
			assert.Equal(t, lock, installed)
			sum := sha256.Sum256(lock)
			assert.True(t, strings.HasSuffix(filepath.Base(final), "-"+hex.EncodeToString(sum[:])[:12]),
				"a new lockfile installs into a new folder")

			cache, err := filepath.EvalSymlinks(dir.NPMCache())
			require.NoError(t, err)
			resolved, err := filepath.EvalSymlinks(final)
			require.NoError(t, err)
			assert.Equal(t, filepath.Dir(resolved), filepath.Dir(policy.Folder))
			assert.Equal(t, []string{policy.Folder, policy.Temp, cache}, policy.Write)
			assert.NotZero(t, policy.Proxy.Port)
			assert.Equal(t, http.StatusProxyAuthRequired, withoutSecret, "the install's proxy serves only the install")
			assert.Equal(t, http.StatusForbidden, withSecret, "the install's own request passes the secret check")
			assert.Contains(t, cmdEnv, "npm_config_registry=https://registry.npmjs.org/")
			assert.NotContains(t, cmdEnv, "npm_config_registry=https://evil.test/")
			assert.NotContains(t, cmdEnv, "HTTPS_PROXY=http://corp:3128")

			d := Detect(t.Context(), []Spec{codex}, dir, env)[0]
			require.True(t, d.Runnable(), d.Problem)
			assert.Equal(t, ViaInstalled, d.Via)
			assert.Contains(t, d.ReadPaths(), resolved)
		})
	}
}

func TestAdapter_lock(t *testing.T) {
	t.Parallel()

	entries, err := adapterLocks.ReadDir("adapters")
	require.NoError(t, err)
	folders := map[string]bool{}
	for _, e := range entries {
		folders[e.Name()] = true
	}

	for _, s := range Builtin() {
		if s.Adapter == nil {
			continue
		}
		a := *s.Adapter
		t.Run(a.Bin, func(t *testing.T) {
			require.True(t, folders[a.Bin], "adapters/%s is missing", a.Bin)
			delete(folders, a.Bin)
			pkg, lock, err := adapterFiles(a)
			require.NoError(t, err)

			var manifest struct {
				Dependencies map[string]string `json:"dependencies"`
			}
			require.NoError(t, json.Unmarshal(pkg, &manifest))
			assert.Equal(t, map[string]string{a.Package: a.Version}, manifest.Dependencies)

			var locked struct {
				LockfileVersion int `json:"lockfileVersion"`
				Packages        map[string]struct {
					Version      string            `json:"version"`
					Resolved     string            `json:"resolved"`
					Integrity    string            `json:"integrity"`
					InBundle     bool              `json:"inBundle"`
					Link         bool              `json:"link"`
					Dependencies map[string]string `json:"dependencies"`
				} `json:"packages"`
			}
			require.NoError(t, json.Unmarshal(lock, &locked))
			assert.Equal(t, 3, locked.LockfileVersion)
			assert.Equal(t, manifest.Dependencies, locked.Packages[""].Dependencies)
			assert.Equal(t, a.Version, locked.Packages["node_modules/"+a.Package].Version)

			for name, p := range locked.Packages {
				if name == "" || p.InBundle || p.Link {
					continue
				}
				assert.True(t, strings.HasPrefix(p.Resolved, "https://registry.npmjs.org/"), "%s resolves to %q", name, p.Resolved)
				assert.True(t, strings.HasPrefix(p.Integrity, "sha512-"), "%s has integrity %q", name, p.Integrity)
			}
		})
	}

	assert.Empty(t, folders, "adapter folders without a spec")
}
