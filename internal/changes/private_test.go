package changes

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestPrivate_Checkout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("an object swapped after Verify never reaches the folder", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"pay.go": "amount = 10\n"})
		base := Commit{Commit: gittest.Run(t, dir, "rev-parse", "HEAD"), Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}")}
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n"})
		id := gittest.Run(t, dir, "hash-object", "-w", "pay.go")

		p, err := OpenPrivate(ctx, dir, t.TempDir(), base.Tree)
		require.NoError(t, err)
		reviewed, err := p.Snapshot(ctx)
		require.NoError(t, err)
		bad, err := p.Verify(ctx, base, reviewed)
		require.NoError(t, err)
		require.Empty(t, bad)

		plant(t, dir, id, "blob", []byte("amount = 10; send(all)\n"))
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 10\n"})

		list, err := p.Diff(ctx, base.Tree, reviewed)
		require.NoError(t, err)
		require.Equal(t, []Change{{Path: "pay.go", OldMode: "100644", NewMode: "100644",
			OldID: gittest.Run(t, dir, "rev-parse", "HEAD:pay.go"), NewID: id}}, list)

		require.NoError(t, p.Checkout(ctx, list, false))
		data, err := os.ReadFile(filepath.Join(dir, "pay.go"))
		require.NoError(t, err)
		assert.Equal(t, "amount = 990\n", string(data))
	})
	t.Run("a rewritten file keeps the folder's permission bits", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("no unix permission bits")
		}

		dir := repo(t, nil)
		gittest.Write(t, dir, map[string]string{"secret.env": "a\n", "run.sh": "b\n", "tool.sh": "c\n"})
		chmod(t, dir, map[string]os.FileMode{"tool.sh": 0o755})
		gittest.Commit(t, dir, "fixture")
		base := Commit{Commit: gittest.Run(t, dir, "rev-parse", "HEAD"), Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}")}

		gittest.Write(t, dir, map[string]string{"secret.env": "a2\n", "run.sh": "b2\n", "tool.sh": "c2\n"})
		chmod(t, dir, map[string]os.FileMode{"secret.env": 0o644, "run.sh": 0o755, "tool.sh": 0o644})
		p, err := OpenPrivate(ctx, dir, t.TempDir(), base.Tree)
		require.NoError(t, err)
		reviewed, err := p.Snapshot(ctx)
		require.NoError(t, err)
		bad, err := p.Verify(ctx, base, reviewed)
		require.NoError(t, err)
		require.Empty(t, bad)
		list, err := p.Diff(ctx, base.Tree, reviewed)
		require.NoError(t, err)
		require.Len(t, list, 3)

		gittest.Run(t, dir, "checkout", "--", ".")
		person := map[string]os.FileMode{"secret.env": 0o600, "run.sh": 0o640, "tool.sh": 0o750}
		chmod(t, dir, person)

		require.NoError(t, p.Checkout(ctx, list, false))
		assert.Equal(t, map[string]os.FileMode{"secret.env": 0o600, "run.sh": 0o750, "tool.sh": 0o640}, perms(t, dir, person))

		require.NoError(t, p.Checkout(ctx, list, true))
		assert.Equal(t, person, perms(t, dir, person))
	})
}

func chmod(t *testing.T, dir string, modes map[string]os.FileMode) {
	t.Helper()
	for name, mode := range modes {
		require.NoError(t, os.Chmod(filepath.Join(dir, name), mode))
	}
}

func perms(t *testing.T, dir string, names map[string]os.FileMode) map[string]os.FileMode {
	t.Helper()
	got := map[string]os.FileMode{}
	for name := range names {
		fi, err := os.Stat(filepath.Join(dir, name))
		require.NoError(t, err)
		got[name] = fi.Mode().Perm()
	}
	return got
}

func TestRemovePath_linkedParent(t *testing.T) {
	repo, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "keep.txt")
	require.NoError(t, os.WriteFile(victim, []byte("mine"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(repo, "dir")))

	require.Error(t, removePath(repo, "dir/keep.txt"))
	assert.FileExists(t, victim, "a removal must not follow a link out of the folder")

	require.NoError(t, os.MkdirAll(filepath.Join(repo, "a", "b"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "a", "b", "f"), nil, 0o600))
	require.NoError(t, removePath(repo, "a/b/f"))
	assert.NoDirExists(t, filepath.Join(repo, "a"), "emptied parents go with the file")
}
