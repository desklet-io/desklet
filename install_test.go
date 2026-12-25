package desklet

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRelease struct {
	version   string
	latest    string
	files     map[string][]byte
	checksums string
}

func newFakeRelease(t *testing.T, version string) *fakeRelease {
	t.Helper()
	archive := fmt.Sprintf("desklet_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	data := stubArchive(t, "#!/bin/sh\necho \"desklet "+version+"\"\n")
	sum := sha256.Sum256(data)
	return &fakeRelease{
		version:   version,
		latest:    "/tag/v" + version,
		files:     map[string][]byte{archive: data},
		checksums: hex.EncodeToString(sum[:]) + "  " + archive + "\n",
	}
}

func stubArchive(t *testing.T, script string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "desklet", Mode: 0o755, Size: int64(len(script))}))
	_, err := tw.Write([]byte(script))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func (f *fakeRelease) serve(t *testing.T) string {
	t.Helper()
	prefix := "/download/v" + f.version + "/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/latest":
			http.Redirect(w, r, f.latest, http.StatusFound)
		case r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/tag/"):
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == prefix+"checksums.txt" && f.checksums != "":
			_, _ = w.Write([]byte(f.checksums))
		case strings.HasPrefix(r.URL.Path, prefix) && f.files[strings.TrimPrefix(r.URL.Path, prefix)] != nil:
			_, _ = w.Write(f.files[strings.TrimPrefix(r.URL.Path, prefix)])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func toolDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"curl", "tar", "gzip", "awk", "cut", "mktemp", "uname", "install", "rm", "mkdir", "grep",
		"sed", "cat", "sha256sum", "shasum", "perl"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		require.NoError(t, os.Symlink(path, filepath.Join(dir, name)))
	}
	return dir
}

func installPath(t *testing.T, dirs ...string) string {
	t.Helper()
	return "PATH=" + strings.Join(append(dirs, toolDir(t)), string(os.PathListSeparator))
}

func fakeTool(t *testing.T, dir, name, script string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755))
}

func installCmd(t *testing.T, args []string, releasesURL, version, dir string, env ...string) *exec.Cmd {
	t.Helper()
	script, err := os.Open("install.sh")
	require.NoError(t, err)
	t.Cleanup(func() { _ = script.Close() })

	cmd := exec.Command("sh", append([]string{"-s", "--"}, args...)...)
	cmd.Stdin = script
	cmd.Env = append(os.Environ(),
		"DESKLET_RELEASES_URL="+releasesURL,
		"DESKLET_VERSION="+version,
		"DESKLET_INSTALL_DIR="+dir,
		"HOME="+t.TempDir(),
		installPath(t),
	)
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

func runInstall(t *testing.T, releasesURL, version, dir string, env ...string) (string, error) {
	t.Helper()
	out, err := installCmd(t, nil, releasesURL, version, dir, env...).CombinedOutput()
	return string(out), err
}

func TestInstall_script(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh targets macOS and Linux")
	}

	tests := []struct {
		name    string
		release string
		version string
		setup   func(f *fakeRelease)
		wantErr string
	}{
		{name: "latest via the redirect"},
		{name: "tag with v", version: "v1.2.3"},
		{name: "tag without v", version: "1.2.3"},
		{name: "a prerelease named in DESKLET_VERSION", release: "1.2.3-rc.1", version: "v1.2.3-rc.1"},
		{
			name:    "checksum mismatch",
			setup:   func(f *fakeRelease) { f.checksums = strings.Repeat("0", 64) + f.checksums[64:] },
			wantErr: "checksum mismatch",
		},
		{
			name:    "missing checksum line",
			setup:   func(f *fakeRelease) { f.checksums = strings.Repeat("0", 64) + "  desklet_other.tar.gz\n" },
			wantErr: "checksums.txt has no entry",
		},
		{
			name: "unknown version", version: "9.9.9",
			wantErr: "desklet v9.9.9 for " + runtime.GOOS + "/" + runtime.GOARCH + " not found",
		},
		{
			name:    "no releases yet",
			setup:   func(f *fakeRelease) { f.latest = "/" },
			wantErr: "no desklet release found",
		},
		{
			name:    "no checksums.txt",
			setup:   func(f *fakeRelease) { f.checksums = "" },
			wantErr: "cannot download checksums.txt for v1.2.3",
		},
		{name: "invalid version", version: "../1.2.3", wantErr: "invalid version"},
		{name: "shell metacharacters in the version", version: "1.2.3;x", wantErr: "invalid version"},
		{name: "a bare v", version: "v", wantErr: "invalid version"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			release := tt.release
			if release == "" {
				release = "1.2.3"
			}
			f := newFakeRelease(t, release)
			if tt.setup != nil {
				tt.setup(f)
			}
			dir := filepath.Join(t.TempDir(), "missing", "bin")

			out, err := runInstall(t, f.serve(t), tt.version, dir)

			if tt.wantErr != "" {
				require.Error(t, err, out)
				assert.Contains(t, out, tt.wantErr)
				assert.NoFileExists(t, filepath.Join(dir, "desklet"))
				return
			}
			require.NoError(t, err, out)
			assert.Contains(t, out, dir+" is not on your PATH")
			assert.Contains(t, out, "desklet host connect")

			ver, err := exec.Command(filepath.Join(dir, "desklet")).Output()
			require.NoError(t, err)
			assert.Equal(t, "desklet "+release+"\n", string(ver))
		})
	}
}

func TestInstall_pathNotice(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh targets macOS and Linux")
	}

	home := t.TempDir()
	homeBin := filepath.Join(home, ".local", "bin")
	otherBin := filepath.Join(t.TempDir(), "bin")
	bashrc := "~/.bashrc"
	if runtime.GOOS == "darwin" {
		bashrc = "~/.bash_profile"
	}

	tests := []struct {
		name   string
		shell  string
		dir    string
		onPath bool
		want   string
	}{
		{
			name:  "zsh",
			shell: "/bin/zsh",
			dir:   homeBin,
			want:  `echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc`,
		},
		{
			name:  "bash",
			shell: "/bin/bash",
			dir:   homeBin,
			want:  `echo 'export PATH="$HOME/.local/bin:$PATH"' >> ` + bashrc + ` && source ` + bashrc,
		},
		{name: "fish", shell: "/usr/bin/fish", dir: homeBin, want: `fish_add_path "$HOME/.local/bin"`},
		{
			name:  "another shell and a folder outside home",
			shell: "/bin/ksh",
			dir:   otherBin,
			want:  `echo 'export PATH="` + otherBin + `:$PATH"' >> ~/.profile && . ~/.profile`,
		},
		{name: "already on PATH", shell: "/bin/zsh", dir: otherBin, onPath: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := []string{"HOME=" + home, "SHELL=" + tt.shell}
			if tt.onPath {
				env = append(env, installPath(t, tt.dir))
			}

			out, err := runInstall(t, newFakeRelease(t, "1.2.3").serve(t), "", tt.dir, env...)
			require.NoError(t, err, out)

			if tt.onPath {
				assert.NotContains(t, out, "Action needed")
				return
			}
			assert.Contains(t, out, "Action needed")
			assert.Contains(t, out, tt.want)
		})
	}
}

const (
	fakeCosign = `case "$1 $2" in
"version ") echo "GitVersion:    $FAKE_COSIGN_VERSION" ;;
"verify-blob --help") echo "$FAKE_COSIGN_HELP" ;;
*) echo "cosign $*" >> "$FAKE_LOG"; exit "$FAKE_EXIT" ;;
esac
`
	fakeGH = `case "$1 $2 $3" in
"auth status ") exit "$FAKE_GH_AUTH" ;;
"attestation verify --help") echo "--source-ref string" ;;
*) echo "gh $*" >> "$FAKE_LOG"; exit "$FAKE_EXIT" ;;
esac
`
)

func TestInstall_signature(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh targets macOS and Linux")
	}

	const (
		identity = "--certificate-identity https://github.com/desklet-io/desklet/.github/workflows/release.yml@refs/tags/v1.2.3"
		issuer   = "--certificate-oidc-issuer https://token.actions.githubusercontent.com"
		note     = "only the checksum was checked"
	)
	v2Help := "--new-bundle-format=false:"

	tests := []struct {
		name       string
		cosign     bool
		cosignVer  string
		cosignHelp string
		gh         bool
		ghAuth     string
		noBundle   bool
		exit       string
		url        string
		want       []string
		wantLog    []string
		notLog     []string
		wantErr    string
	}{
		{
			name: "cosign checks the signature", cosign: true, cosignVer: "v2.6.1", cosignHelp: v2Help, gh: true,
			want:    []string{"Checked the signature of checksums.txt with cosign"},
			wantLog: []string{"cosign verify-blob --new-bundle-format --bundle ", identity, issuer},
			notLog:  []string{"gh "},
		},
		{
			name: "cosign v3 checks without the deprecated flag", cosign: true, cosignVer: "v3.1.4",
			want:    []string{"Checked the signature"},
			wantLog: []string{"cosign verify-blob --bundle ", identity, issuer},
			notLog:  []string{"--new-bundle-format"},
		},
		{
			name: "a bad signature installs nothing", cosign: true, cosignVer: "v3.1.4", gh: true, exit: "1",
			wantErr: "the signature of checksums.txt for v1.2.3 does not verify",
		},
		{
			name: "a missing signature file installs nothing", cosign: true, cosignVer: "v3.1.4", noBundle: true,
			wantErr: "cannot download the signature of checksums.txt for v1.2.3",
		},
		{
			name: "an old cosign is skipped", cosign: true, cosignVer: "v2.2.0", cosignHelp: "--bundle string",
			want:   []string{note},
			notLog: []string{"verify-blob"},
		},
		{
			name: "gh checks the provenance", gh: true,
			want: []string{"Checked the build provenance with gh"},
			wantLog: []string{
				"gh attestation verify ", "--repo desklet-io/desklet",
				"--signer-workflow desklet-io/desklet/.github/workflows/release.yml", "--source-ref refs/tags/v1.2.3",
			},
		},
		{name: "a failed provenance check installs nothing", gh: true, exit: "1", wantErr: "build provenance of desklet_1.2.3_"},
		{name: "gh not signed in is skipped", gh: true, ghAuth: "1", want: []string{note}, notLog: []string{"gh "}},
		{name: "neither tool", want: []string{note}},
		{name: "plain http to another host is refused", url: "http://example.invalid", wantErr: "must start with https://"},
		{name: "plain http to a lookalike host is refused", url: "http://localhost.evil.example", wantErr: "must start with https://"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeRelease(t, "1.2.3")
			if !tt.noBundle {
				f.files["checksums.txt.sigstore.json"] = []byte("{}")
			}
			url := tt.url
			if url == "" {
				url = f.serve(t)
			}

			fakes := t.TempDir()
			if tt.cosign {
				fakeTool(t, fakes, "cosign", fakeCosign)
			}
			if tt.gh {
				fakeTool(t, fakes, "gh", fakeGH)
			}
			log := filepath.Join(t.TempDir(), "log")
			exit, ghAuth := cmp.Or(tt.exit, "0"), cmp.Or(tt.ghAuth, "0")
			dir := filepath.Join(t.TempDir(), "bin")

			out, err := runInstall(t, url, "1.2.3", dir, installPath(t, fakes), "FAKE_LOG="+log, "FAKE_EXIT="+exit,
				"FAKE_GH_AUTH="+ghAuth, "FAKE_COSIGN_VERSION="+tt.cosignVer, "FAKE_COSIGN_HELP="+tt.cosignHelp)
			logged, _ := os.ReadFile(log)

			if tt.wantErr != "" {
				require.Error(t, err, out)
				assert.Contains(t, out, tt.wantErr)
				assert.NoFileExists(t, filepath.Join(dir, "desklet"))
				return
			}
			require.NoError(t, err, out)
			assert.FileExists(t, filepath.Join(dir, "desklet"))
			for _, want := range tt.want {
				assert.Contains(t, out, want)
			}
			for _, want := range tt.wantLog {
				assert.Contains(t, string(logged), want)
			}
			for _, not := range tt.notLog {
				assert.NotContains(t, string(logged), not)
			}
		})
	}
}
