package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHidden(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(base, "home")
	rules := DefaultReadListRules(runtime.GOOS, home)

	mise := ".local/share/mise/installs"
	tests := []struct {
		name     string
		path     []string
		programs map[string][]string
		links    map[string]string
		readable []string
		want     []HiddenFolder
	}{
		{name: "the owner's mise toolchains group under installs",
			path: []string{mise + "/bun/latest/bin", mise + "/node/24.14.1/bin",
				mise + "/npm-openai-codex/latest/node_modules/.bin"},
			programs: map[string][]string{mise + "/bun/latest/bin": {"bun", "bunx"},
				mise + "/node/24.14.1/bin": {"node", "npm"}},
			want: []HiddenFolder{{Add: mise, Programs: []string{"bun", "bunx", "node", "npm"},
				Entries: []string{mise + "/bun/latest/bin", mise + "/node/24.14.1/bin",
					mise + "/npm-openai-codex/latest/node_modules/.bin"}}}},
		{name: "nvm groups under versions", path: []string{".nvm/versions/node/v18.17.1/bin"},
			want: []HiddenFolder{{Add: ".nvm/versions", Entries: []string{".nvm/versions/node/v18.17.1/bin"}}}},
		{name: "a shim folder gets no command, cargo's bin does",
			path: []string{".local/share/mise/shims", ".cargo/bin"},
			want: []HiddenFolder{{Shim: true, Entries: []string{".local/share/mise/shims"}},
				{Add: ".cargo/bin", Entries: []string{".cargo/bin"}}}},
		{name: "a bin folder never widens to its parent",
			path: []string{"go/bin", ".fly/bin", ".local/bin", "work/tools/bin", "bin"},
			want: []HiddenFolder{{Add: "go/bin", Entries: []string{"go/bin"}},
				{Add: ".fly/bin", Entries: []string{".fly/bin"}}, {Add: ".local/bin", Entries: []string{".local/bin"}},
				{Add: "work/tools/bin", Entries: []string{"work/tools/bin"}}, {Add: "bin", Entries: []string{"bin"}}}},
		{name: "a refused folder gets no command", path: []string{".ssh/bin"},
			want: []HiddenFolder{{Entries: []string{".ssh/bin"}}}},
		{name: "readable, relative, missing and repeated entries are skipped",
			path: []string{".cargo/bin", "/usr/bin", "rel/bin", "missing/bin", ".cargo/bin"}, readable: []string{".cargo"},
			want: []HiddenFolder{}},
		{name: "links out of the folder get no command, links inside it count",
			path:     []string{".local/bin", "tools/bin"},
			programs: map[string][]string{".local/share/claude": {"claude"}, "tools/bin": {"real-lint"}},
			links: map[string]string{".local/bin/claude": ".local/share/claude/claude",
				"tools/bin/lint": "tools/bin/real-lint", "tools/bin/fmt": ".local/share/claude/claude"},
			want: []HiddenFolder{{Entries: []string{".local/bin"}, Programs: []string{"claude"}},
				{Add: "tools/bin", Entries: []string{"tools/bin"}, Programs: []string{"lint", "real-lint"}}}},
		{name: "programs are capped", path: []string{"tools"},
			programs: map[string][]string{"tools": {"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
			want: []HiddenFolder{{Add: "tools", Entries: []string{"tools"},
				Programs: []string{"a", "b", "c", "d", "e", "f", "g", "h", "…"}}}},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.programs) > 0 && runtime.GOOS == "windows" {
				t.Skip("no executable bit on windows")
			}
			home := filepath.Join(home, fmt.Sprint(i))
			rules := rules
			rules.Home = home
			rules.Credentials = []string{filepath.Join(home, ".ssh")}
			abs := func(p string) string {
				if p == "rel/bin" || strings.HasPrefix(p, "/") {
					return p
				}
				return filepath.Join(home, filepath.FromSlash(p))
			}

			var path []string
			for _, p := range tc.path {
				if p != "missing/bin" && p != "rel/bin" && !strings.HasPrefix(p, "/") {
					require.NoError(t, os.MkdirAll(abs(p), 0o755))
				}
				path = append(path, abs(p))
			}
			for dir, names := range tc.programs {
				require.NoError(t, os.MkdirAll(abs(dir), 0o755))
				for _, n := range names {
					require.NoError(t, os.WriteFile(filepath.Join(abs(dir), n), nil, 0o755))
				}
				require.NoError(t, os.WriteFile(filepath.Join(abs(dir), "README"), nil, 0o644))
			}
			for link, target := range tc.links {
				require.NoError(t, os.MkdirAll(filepath.Dir(abs(link)), 0o755))
				require.NoError(t, os.Symlink(abs(target), abs(link)))
			}
			roots := []string{"/usr"}
			for _, r := range tc.readable {
				roots = append(roots, abs(r))
			}

			want := []HiddenFolder{}
			for _, h := range tc.want {
				if h.Add != "" {
					h.Add = abs(h.Add)
				}
				for j, e := range h.Entries {
					h.Entries[j] = abs(e)
				}
				want = append(want, h)
			}
			assert.Equal(t, want, Hidden(strings.Join(path, string(filepath.ListSeparator)), roots, rules))
		})
	}
}

func TestReadAddCommand(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "Users", "ann")
	tests := []struct {
		name, hostDir, folder, want string
	}{
		{name: "the default host", folder: filepath.Join(home, ".local", "share", "mise", "installs"),
			want: "desklet host protection read add ~/.local/share/mise/installs"},
		{name: "a host with its own directory carries the flag", hostDir: "/srv/desklet host",
			folder: filepath.Join(home, "go", "bin"),
			want:   "desklet host --host-dir '/srv/desklet host' protection read add ~/go/bin"},
		{name: "a host directory in home is shown from ~", hostDir: filepath.Join(home, "desklet-host"),
			folder: filepath.Join(home, "go", "bin"),
			want:   "desklet host --host-dir ~/desklet-host protection read add ~/go/bin"},
		{name: "a folder outside home with a space", folder: "/opt/my tools/bin",
			want: "desklet host protection read add '/opt/my tools/bin'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ReadAddCommand(home, tc.hostDir, tc.folder))
		})
	}
}
