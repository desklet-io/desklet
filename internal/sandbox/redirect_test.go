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

func TestRedirectCheck_Check(t *testing.T) {
	tests := []struct {
		name     string
		git      bool
		copy     bool
		before   []string
		plant    []string
		links    []string
		ownLinks []string
		replaced []string
		retarget []string
		deleted  []string
		readOnly []string
		locked   []string
		want     []string
		remain   []string
	}{
		{name: "a planted commondir is removed and reported", git: true,
			plant: []string{".git/commondir"}, want: []string{".git/commondir"}, remain: []string{".git/config"}},
		{name: "files present at launch are left alone", git: true, want: nil, remain: []string{".git/config"}},
		{name: "a new .git in a non-git folder is removed", plant: []string{".git/config"}, want: []string{".git"}},
		{name: "a copy's own redirect files are removed", git: true, copy: true,
			plant:  []string{".git/worktrees/tsk_1/commondir", ".git/worktrees/tsk_1/gitdir", ".git/worktrees/tsk_1/config.worktree"},
			want:   []string{".git/worktrees/tsk_1/commondir", ".git/worktrees/tsk_1/gitdir", ".git/worktrees/tsk_1/config.worktree"},
			remain: []string{".git/config"}},
		{name: "a planted file in folders made read-only is still removed", git: true,
			plant: []string{".git/commondir"}, readOnly: []string{".git"},
			want: []string{".git/commondir"}, remain: []string{".git/config"}},
		{name: "a planted .git with read-only folders inside is removed", plant: []string{".git/a/b"},
			readOnly: []string{".git/a", ".git"}, want: []string{".git"}},
		{name: "a folder made unreadable does not hide a later link", git: true, before: []string{".git/0/x"},
			links: []string{".git/logs"}, locked: []string{".git/0"}, want: []string{".git/logs"}},
		{name: "a linked .git/worktrees is removed", git: true,
			links: []string{".git/worktrees"}, want: []string{".git/worktrees"}},
		{name: "a linked worktree entry is removed", git: true, before: []string{".git/worktrees/wt/gitdir"},
			links: []string{".git/worktrees/evil"}, want: []string{".git/worktrees/evil"},
			remain: []string{".git/worktrees/wt/gitdir"}},
		{name: "a linked nested modules folder is removed", git: true, before: []string{".git/modules/evil/config"},
			links: []string{".git/modules/evil/modules"}, want: []string{".git/modules/evil/modules"},
			remain: []string{".git/modules/evil/config"}},
		{name: "a planted reflog link deep in .git is removed", git: true, before: []string{".git/logs/refs/heads/main"},
			links: []string{".git/logs/HEAD"}, want: []string{".git/logs/HEAD"},
			remain: []string{".git/logs/refs/heads/main"}},
		{name: "a link the person had before the run is left alone", git: true, before: []string{".git/info/x"},
			ownLinks: []string{".git/info/exclude"}, want: nil},
		{name: "a person's link swapped for a folder is restored", git: true, before: []string{".git/info/x"},
			ownLinks: []string{".git/hooks"}, replaced: []string{".git/hooks"}, want: []string{".git/hooks"}},
		{name: "a person's link pointed elsewhere is restored", git: true, before: []string{".git/info/x"},
			ownLinks: []string{".git/info/exclude"}, retarget: []string{".git/info/exclude"}, want: []string{".git/info/exclude"}},
		{name: "a person's link the run deleted is restored", git: true, before: []string{".git/info/x"},
			ownLinks: []string{".git/info/exclude"}, deleted: []string{".git/info/exclude"}, want: []string{".git/info/exclude"}},
		{name: "a real worktrees folder is left alone", git: true, before: []string{".git/worktrees/wt/gitdir"},
			want: nil, remain: []string{".git/worktrees/wt/gitdir"}},
		{name: "a HEAD planted at the folder's root is removed", git: true,
			plant: []string{"HEAD"}, want: []string{"HEAD"}, remain: []string{".git/config"}},
		{name: "a HEAD planted at a non-git folder's root is removed", plant: []string{"HEAD"}, want: []string{"HEAD"}},
		{name: "a HEAD planted at a copy's root is removed", git: true, copy: true,
			plant: []string{".desklet/worktrees/tsk_1/HEAD"}, want: []string{".desklet/worktrees/tsk_1/HEAD"}},
		{name: "a HEAD file the folder had before the run is left alone", git: true, before: []string{"HEAD"},
			want: nil, remain: []string{"HEAD"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := t.TempDir()
			if tt.git {
				require.NoError(t, os.MkdirAll(filepath.Join(folder, ".git"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(folder, ".git", "config"), nil, 0o600))
			}
			for _, rel := range tt.before {
				path := filepath.Join(folder, filepath.FromSlash(rel))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, nil, 0o600))
			}
			target := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(target, "keep"), nil, 0o600))
			for _, rel := range tt.ownLinks {
				require.NoError(t, os.Symlink(target, filepath.Join(folder, filepath.FromSlash(rel))))
			}
			p := Policy{Folder: folder, GitDir: filepath.Join(folder, ".git")}
			if tt.copy {
				p.Worktree = filepath.Join(folder, ".desklet", "worktrees", "tsk_1")
			}
			check, err := NewRedirectCheck(p)
			require.NoError(t, err)

			for _, rel := range tt.plant {
				path := filepath.Join(folder, filepath.FromSlash(rel))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte("/elsewhere\n"), 0o600))
			}

			for _, rel := range tt.links {
				require.NoError(t, os.Symlink(target, filepath.Join(folder, filepath.FromSlash(rel))))
			}

			for _, rel := range tt.replaced {
				path := filepath.Join(folder, filepath.FromSlash(rel))
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.MkdirAll(path, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(path, "pre-commit"), nil, 0o700))
			}

			for _, rel := range tt.retarget {
				path := filepath.Join(folder, filepath.FromSlash(rel))
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.Symlink(t.TempDir(), path))
			}
			for _, rel := range tt.deleted {
				require.NoError(t, os.Remove(filepath.Join(folder, filepath.FromSlash(rel))))
			}

			for _, rel := range tt.readOnly {
				require.NoError(t, os.Chmod(filepath.Join(folder, filepath.FromSlash(rel)), 0o555))
			}
			for _, rel := range tt.locked {
				require.NoError(t, os.Chmod(filepath.Join(folder, filepath.FromSlash(rel)), 0))
			}

			found, kept, err := check.Check()
			require.NoError(t, err)
			assert.Equal(t, tt.want, found)
			assert.Empty(t, kept)
			for _, rel := range tt.plant {
				assert.NoFileExists(t, filepath.Join(folder, filepath.FromSlash(rel)))
			}
			for _, rel := range tt.links {
				_, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(rel)))
				assert.ErrorIs(t, err, fs.ErrNotExist)
			}
			assert.FileExists(t, filepath.Join(target, "keep"), "only the link goes, never what it points to")
			for _, rel := range tt.remain {
				assert.FileExists(t, filepath.Join(folder, filepath.FromSlash(rel)))
			}
			for _, rel := range tt.ownLinks {
				got, err := os.Readlink(filepath.Join(folder, filepath.FromSlash(rel)))
				require.NoError(t, err, "the person's link is back")
				assert.Equal(t, target, got, "the person's link points where it did")
			}
		})
	}
}

func TestRedirectCheck_RemovePlaceholders(t *testing.T) {
	folder := t.TempDir()
	gitDir := filepath.Join(folder, ".git")
	other := filepath.Join(gitDir, "worktrees", "tsk_1")
	require.NoError(t, os.MkdirAll(other, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(other, "config.worktree"), []byte("[core]\n"), 0o600))
	mine := filepath.Join(gitDir, "worktrees", "tsk_2")
	require.NoError(t, os.MkdirAll(mine, 0o755))
	p := Policy{Folder: folder, GitDir: gitDir, GitMetaDirs: []string{other, mine}}

	require.NoError(t, makePlaceholders(placeholderPaths(p)))
	check, err := NewRedirectCheck(p)
	require.NoError(t, err)
	commondir, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	require.NoError(t, err)
	assert.Equal(t, ".\n", string(commondir), "git reads it as the folder's own .git")

	removed, kept, err := check.Check()
	require.NoError(t, err)
	assert.Empty(t, removed, "placeholders are not planted files")
	assert.Empty(t, kept)
	assert.FileExists(t, filepath.Join(gitDir, "commondir"), "the run may still have them mounted")

	require.NoError(t, check.RemovePlaceholders())
	for _, path := range []string{"commondir", "config.worktree", "worktrees/tsk_2/config.worktree"} {
		assert.NoFileExists(t, filepath.Join(gitDir, filepath.FromSlash(path)))
	}
	assert.FileExists(t, filepath.Join(other, "config.worktree"), "the person's own file stays")
}

func TestAddOwnerAccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows keeps no unix permission bits")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "refs", "locked")
	require.NoError(t, os.MkdirAll(locked, 0o755))
	require.NoError(t, os.Chmod(locked, 0o055))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	require.NoError(t, os.Mkdir(secret, 0o500))
	t.Cleanup(func() { _ = os.Chmod(secret, 0o700) })
	require.NoError(t, os.Symlink(secret, filepath.Join(root, "refs", "swapped")))

	addOwnerAccess(root, locked)
	addOwnerAccess(root, filepath.Join(root, "refs", "swapped"))
	addOwnerAccess(root, secret)

	info, err := os.Stat(locked)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o755), info.Mode().Perm())
	info, err = os.Stat(secret)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o500), info.Mode().Perm(), "nothing outside root changes")
}

func TestNewRedirectCheck(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder mode that stops reads")
	}
	folder := t.TempDir()
	gitDir := filepath.Join(folder, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "info"), 0o755))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(gitDir, "info", "exclude")))
	require.NoError(t, os.Chmod(gitDir, 0))
	t.Cleanup(func() { _ = os.Chmod(gitDir, 0o755) })

	_, err := NewRedirectCheck(Policy{Folder: folder, GitDir: gitDir})
	require.Error(t, err, "a baseline missing a link would have the check remove the person's own link")
	assert.Contains(t, err.Error(), "cannot read "+gitDir)
}
