package sandbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadListRules_Check(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	home := filepath.Join(base, "home")
	own := filepath.Join(base, "desklet-host")
	for _, d := range []string{".cargo", ".rustup", ".ssh/keys", ".config/gh", ".claude"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, d), 0o755))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(own, "runtimes"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), nil, 0o600))

	rules := DefaultReadListRules(runtime.GOOS, home, own)

	type row struct {
		name   string
		path   string
		want   string
		reason string
		err    string
		is     error
	}
	tests := []row{
		{name: "toolchain dir", path: "~/.cargo", want: filepath.Join(home, ".cargo")},
		{name: "absolute path", path: filepath.Join(home, ".rustup"), want: filepath.Join(home, ".rustup")},
		{name: "a file", path: "~/.gitconfig", want: filepath.Join(home, ".gitconfig")},
		{name: "the home folder", path: "~", reason: ReasonWide},
		{name: "the root", path: filepath.VolumeName(base) + string(filepath.Separator), reason: ReasonWide},
		{name: "a folder holding the home", path: base, reason: ReasonWide},
		{name: "ssh keys", path: "~/.ssh", reason: ReasonCredentials},
		{name: "inside ssh keys", path: "~/.ssh/keys", reason: ReasonCredentials},
		{name: "a folder holding gh tokens", path: "~/.config", reason: ReasonCredentials},
		{name: "agent settings", path: "~/.claude", reason: ReasonAgents},
		{name: "the host directory", path: own, reason: ReasonOwn},
		{name: "inside the host directory", path: filepath.Join(own, "runtimes"), reason: ReasonOwn},
		{name: "relative path", path: ".cargo", err: "not an absolute path"},
		{name: "missing path", path: "~/.missing", err: "check read path", is: fs.ErrNotExist},
	}
	if runtime.GOOS == "darwin" {
		tests = append(tests, row{name: "ssh keys in other case", path: "~/.SSH", reason: ReasonCredentials})
	}
	if runtime.GOOS == "windows" {
		tests = append(tests, row{name: "backslashes after the tilde", path: `~\.cargo`, want: filepath.Join(home, ".cargo")})
	}
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "tools")))
		require.NoError(t, os.Symlink(filepath.Join(own, "runtimes"), filepath.Join(home, "rt")))
		tests = append(tests,
			row{name: "a link to ssh keys", path: "~/tools", reason: ReasonCredentials},
			row{name: "a link into the host directory", path: "~/rt", reason: ReasonOwn})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := rules.Check(tt.path)
			switch {
			case tt.reason != "":
				var refused *RefusedError
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, tt.reason, refused.Reason)
			case tt.err != "":
				require.ErrorContains(t, err, tt.err)
				if tt.is != nil {
					assert.ErrorIs(t, err, tt.is)
				}
			default:
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestCredentialFiles(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	files := map[string]bool{
		"credentials.toml":           true,
		".gem/credentials":           true,
		"tools/node/.npmrc":          true,
		"tools/.m2/settings.xml":     true,
		"config.toml":                false,
		"bin/cargo":                  false,
		"registry/credentials/index": false,
	}
	var want []string
	for name, cred := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		if cred {
			want = append(want, path)
		}
	}

	got, err := CredentialFiles(dir)
	require.NoError(t, err)
	assert.ElementsMatch(t, want, got)
}
