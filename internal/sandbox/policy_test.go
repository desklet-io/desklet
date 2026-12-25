//go:build darwin || linux

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPolicy(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	proj := filepath.Join(base, "proj")
	git := filepath.Join(proj, ".git")
	wt := filepath.Join(proj, ".desklet", "worktrees", "tsk_1")
	home := filepath.Join(base, "home")
	tmp := filepath.Join(base, "tmp")
	cargo := filepath.Join(base, "user", ".cargo")
	elsewhere := filepath.Join(base, "elsewhere")
	for _, d := range []string{filepath.Join(git, "hooks"), wt, home, tmp, filepath.Join(cargo, "bin"), elsewhere} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(cargo, "credentials.toml"), []byte("token"), 0o600))
	pack := filepath.Join(git, "objects", "pack")
	require.NoError(t, os.MkdirAll(pack, 0o755))
	packs := []string{filepath.Join(pack, "pack-1.idx"), filepath.Join(pack, "pack-1.pack")}
	for _, f := range packs {
		require.NoError(t, os.WriteFile(f, nil, 0o444))
	}
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "config"), nil, 0o600))
	require.NoError(t, os.Symlink(filepath.Join(elsewhere, "config"), filepath.Join(git, "config")))

	opts := PolicyOpts{
		Folder: proj, Home: home, Temp: tmp, Owned: []string{"settings.json"},
		Installs: []string{filepath.Join(base, "bin")}, ReadList: []string{cargo}, System: []string{"/usr"},
		Proxy: Endpoint{Port: 4001}, Gateway: Endpoint{Port: 4002},
	}
	deny := []string{git, filepath.Join(git, "config"), filepath.Join(elsewhere, "config"),
		filepath.Join(git, "config.worktree"), filepath.Join(git, "commondir"), filepath.Join(git, "shallow"),
		filepath.Join(proj, "HEAD")}
	trees := []string{filepath.Join(git, "hooks"), filepath.Join(git, "info"), filepath.Join(proj, ".desklet"),
		filepath.Join(git, "objects", "info")}
	patterns := []string{
		"^" + regexpPath(git) + `/worktrees/[^/]+/(config\.worktree|commondir|gitdir)$`,
		"^" + regexpPath(git) + `/modules/.+/(hooks(/.*)?|config)$`,
	}
	immutable := []string{
		"^" + regexpPath(git) + "/objects/" + strings.Repeat("[0-9a-f]", 2) + "$",
		"^" + regexpPath(git) + "/objects/" + strings.Repeat("[0-9a-f]", 2) +
			"/(" + strings.Repeat("[0-9a-f]", 38) + "|" + strings.Repeat("[0-9a-f]", 62) + ")$",
	}
	ref := filepath.Join(git, "refs", "heads", "desklet", "fix-tsk1")
	log := filepath.Join(git, "logs", "refs", "heads", "desklet", "fix-tsk1")

	plain := Policy{
		Work: proj, Folder: proj, GitDir: git,
		Read:              []string{proj, filepath.Join(base, "bin"), home, tmp, cargo, "/usr"},
		Write:             []string{proj, tmp, home},
		DenyRead:          []string{filepath.Join(cargo, "credentials.toml")},
		DenyWrite:         append(append(append([]string{}, deny...), filepath.Join(home, "settings.json")), packs...),
		DenyWriteTrees:    trees,
		DenyWritePatterns: patterns,
		ImmutablePatterns: immutable,
		Home:              home, Owned: []string{filepath.Join(home, "settings.json")}, Temp: tmp,
		Proxy: Endpoint{Port: 4001}, Gateway: Endpoint{Port: 4002},
	}
	copied := plain
	copied.Work, copied.Worktree = wt, wt
	copied.Read = []string{wt, git, filepath.Join(base, "bin"), home, tmp, cargo, "/usr"}
	copied.Write = []string{wt, filepath.Join(git, "objects"), ref, ref + ".lock", log, log + ".lock",
		filepath.Join(git, "worktrees", "tsk_1"), tmp, home}
	copied.DenyWrite = append(append([]string{}, deny...), filepath.Join(wt, "HEAD"), filepath.Join(wt, ".git"),
		filepath.Join(home, "settings.json"))
	copied.DenyWrite = append(copied.DenyWrite, packs...)

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(proj, link))

	sysLink := filepath.Join(base, "sbin")
	require.NoError(t, os.MkdirAll(filepath.Join(base, "usr", "sbin"), 0o755))
	require.NoError(t, os.Symlink("usr/sbin", sysLink))
	linked := plain
	linked.Read = append(append([]string{}, plain.Read...), filepath.Join(base, "usr", "sbin"))
	linked.Links = []Link{{Path: sysLink, Target: "usr/sbin"}}

	included := plain
	included.Configs = []string{filepath.Join(proj, ".gitconfig")}
	included.DenyWrite = append(append(append([]string{}, deny...), filepath.Join(home, "settings.json"),
		filepath.Join(proj, ".gitconfig")), packs...)

	tests := []struct {
		name    string
		edit    func(o *PolicyOpts)
		want    Policy
		wantErr string
	}{
		{name: "plain folder", edit: func(*PolicyOpts) {}, want: plain},
		{name: "symlinked folder", edit: func(o *PolicyOpts) { o.Folder = link }, want: plain},
		{name: "a symlinked system root is kept as a link", edit: func(o *PolicyOpts) { o.System = []string{"/usr", sysLink} },
			want: linked},
		{name: "an included config inside the folder is denied even before it exists", edit: func(o *PolicyOpts) {
			o.Configs = []string{filepath.Join(proj, ".gitconfig"), filepath.Join(elsewhere, "shared.cfg")}
		}, want: included},
		{name: "separate copy", edit: func(o *PolicyOpts) { o.Worktree, o.Branch = wt, "desklet/fix-tsk1" }, want: copied},
		{name: "copy outside the copies", edit: func(o *PolicyOpts) { o.Worktree, o.Branch = elsewhere, "desklet/fix-tsk1" },
			wantErr: "not in the folder's copies"},
		{name: "copy on another branch", edit: func(o *PolicyOpts) { o.Worktree, o.Branch = wt, "master" },
			wantErr: "bad copy branch"},
		{name: "copy branch climbing out", edit: func(o *PolicyOpts) { o.Worktree, o.Branch = wt, "desklet/../../config" },
			wantErr: "bad copy branch"},
		{name: "owned file outside the home", edit: func(o *PolicyOpts) { o.Owned = []string{"../settings.json"} },
			wantErr: "outside the home"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := opts
			tt.edit(&o)

			got, err := NewPolicy(o)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.want.TmpfsSize = tmpfsSize()
			assert.Equal(t, tt.want, got)
			assert.NotContains(t, got.Write, cargo)
		})
	}

	t.Run("past the pack cap only objects/info stays closed", func(t *testing.T) {
		for i := range maxPackDenies {
			require.NoError(t, os.WriteFile(filepath.Join(pack, fmt.Sprintf("pack-%d.keep", i)), nil, 0o444))
		}

		got, err := NewPolicy(opts)
		require.NoError(t, err)
		assert.Equal(t, plain.DenyWrite[:len(plain.DenyWrite)-len(packs)], got.DenyWrite)
		assert.Equal(t, trees, got.DenyWriteTrees)
	})
}

func TestNewPolicy_links(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, proj, elsewhere string)
		wantLink string
		wantErr  string
	}{
		{name: "linked worktrees", wantLink: ".git/worktrees", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.Symlink("../..", filepath.Join(proj, ".git", "worktrees")))
		}},
		{name: "linked worktree", wantLink: ".git/worktrees/x", setup: func(t *testing.T, proj, elsewhere string) {
			require.NoError(t, os.MkdirAll(filepath.Join(proj, ".git", "worktrees"), 0o755))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(proj, ".git", "worktrees", "x")))
		}},
		{name: "linked modules", wantLink: ".git/modules", setup: func(t *testing.T, proj, elsewhere string) {
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(proj, ".git", "modules")))
		}},
		{name: "linked nested modules", wantLink: ".git/modules/libs/foo/modules",
			setup: func(t *testing.T, proj, _ string) {
				module := filepath.Join(proj, ".git", "modules", "libs", "foo")
				require.NoError(t, os.MkdirAll(module, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(module, "config"), nil, 0o600))
				require.NoError(t, os.Symlink("../../../..", filepath.Join(module, "modules")))
			}},
		{name: "linked .git", wantLink: ".git", setup: func(t *testing.T, proj, elsewhere string) {
			require.NoError(t, os.RemoveAll(filepath.Join(proj, ".git")))
			require.NoError(t, os.Symlink(elsewhere, filepath.Join(proj, ".git")))
		}},
		{name: "a .git file builds", setup: func(t *testing.T, proj, elsewhere string) {
			require.NoError(t, os.RemoveAll(filepath.Join(proj, ".git")))
			require.NoError(t, os.WriteFile(filepath.Join(proj, ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o600))
		}},
		{name: "a linked hooks folder builds", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.MkdirAll(filepath.Join(proj, ".githooks"), 0o755))
			require.NoError(t, os.Symlink("../.githooks", filepath.Join(proj, ".git", "hooks")))
		}},
		{name: "hooks linked over the folder", wantErr: "would cover", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.Symlink("../..", filepath.Join(proj, ".git", "hooks")))
		}},
		{name: ".desklet linked to the parent", wantLink: ".desklet", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.Symlink("..", filepath.Join(proj, ".desklet")))
		}},
		{name: ".desklet linked to the root", wantLink: ".desklet", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.Symlink("/", filepath.Join(proj, ".desklet")))
		}},
		{name: ".desklet linked inside the folder", wantLink: ".desklet", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.MkdirAll(filepath.Join(proj, "state"), 0o755))
			require.NoError(t, os.Symlink("state", filepath.Join(proj, ".desklet")))
		}},
		{name: ".desklet is a file", wantErr: "is not a folder", setup: func(t *testing.T, proj, _ string) {
			require.NoError(t, os.WriteFile(filepath.Join(proj, ".desklet"), nil, 0o600))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			proj, elsewhere := filepath.Join(base, "proj"), filepath.Join(base, "elsewhere")
			for _, d := range []string{filepath.Join(proj, ".git"), elsewhere} {
				require.NoError(t, os.MkdirAll(d, 0o755))
			}
			tt.setup(t, proj, elsewhere)

			_, err = NewPolicy(PolicyOpts{Folder: proj, Home: filepath.Join(base, "home"), Temp: filepath.Join(base, "tmp")})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			if tt.wantLink == "" {
				require.NoError(t, err)
				return
			}
			var linkErr *LinkError
			require.ErrorAs(t, err, &linkErr)
			assert.Equal(t, filepath.Join(proj, filepath.FromSlash(tt.wantLink)), linkErr.Path)
		})
	}
}

func TestNewPolicy_hidden(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
	for _, d := range []string{"proj", "home", "tmp", "sys/var/mysql", "sys/etc/ca"} {
		require.NoError(t, os.MkdirAll(at(d), 0o755))
	}

	got, err := NewPolicy(PolicyOpts{
		Folder: at("proj"), Home: at("home"), Temp: at("tmp"),
		Installs: []string{at("sys/etc/node")}, ReadList: []string{at("sys/var/mysql"), at("proj")},
		System: []string{at("sys")}, Hidden: []string{at("sys/var"), at("sys/etc")}, Reopened: []string{at("sys/etc/ca")},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{at("sys/var"), at("sys/etc")}, got.HideRead)
	assert.Equal(t, []string{at("sys/etc/ca"), at("sys/etc/node"), at("sys/var/mysql")}, got.ReadAgain,
		"the person's own read list and installs win over the hidden trees")
}

func TestSystemHidden(t *testing.T) {
	hidden, reopened := SystemHidden("darwin")
	assert.Equal(t, []string{"/opt/homebrew/var", "/opt/homebrew/etc", "/usr/local/var", "/usr/local/etc"}, hidden)
	assert.Subset(t, reopened, []string{"/opt/homebrew/etc/ca-certificates", "/opt/homebrew/etc/gitconfig",
		"/usr/local/etc/ca-certificates", "/usr/local/etc/gitconfig"})
	for _, r := range reopened {
		assert.True(t, strings.HasSuffix(r, "/ca-certificates") || strings.HasSuffix(r, "/gitconfig") ||
			strings.Contains(r, "/etc/openssl@"), r)
	}

	hidden, reopened = SystemHidden("linux")
	assert.Nil(t, hidden)
	assert.Nil(t, reopened)
}

func TestSystemRoots(t *testing.T) {
	assert.Contains(t, SystemRoots("darwin", "/Library/Developer/CommandLineTools"), "/Library/Developer/CommandLineTools")

	xcode := SystemRoots("darwin", "/Applications/Xcode.app/Contents/Developer")
	assert.Contains(t, xcode, "/Applications/Xcode.app")
	assert.Contains(t, xcode, "/private/var/db/xcode_select_link")
	assert.Contains(t, xcode, "/Library/Preferences/com.apple.dt.Xcode.plist")
	assert.NotContains(t, xcode, "/Library/Developer/CommandLineTools")
}

func regexpPath(p string) string {
	return regexp.QuoteMeta(filepath.ToSlash(p))
}
