package changes

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestReadCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := repo(t, map[string]string{".desklet/copy.toml": "copy = [\".env.test\"]\n"})
	head := gittest.Run(t, dir, "rev-parse", "HEAD")

	data, err := ReadCommit(ctx, dir, "", head, ".desklet/copy.toml")
	require.NoError(t, err)
	assert.Equal(t, "copy = [\".env.test\"]\n", string(data))

	_, err = ReadCommit(ctx, dir, "", head, ".desklet/review.toml")
	require.ErrorIs(t, err, fs.ErrNotExist)

	gittest.Write(t, dir, map[string]string{".desklet/copy.toml": "copy = [\".env\"]\n"})
	gittest.Commit(t, dir, "wider")
	forged := strings.Replace(gittest.Run(t, dir, "cat-file", "commit", head),
		"tree "+gittest.Run(t, dir, "rev-parse", head+"^{tree}"), "tree "+gittest.Run(t, dir, "rev-parse", "HEAD^{tree}"), 1)
	writeLoose(t, dir, head, "commit", forged+"\n")
	_, err = ReadCommit(ctx, dir, "", head, ".desklet/copy.toml")
	require.ErrorIs(t, err, ErrTampered, "a commit that does not match its id names no tree to read")
}

func TestPrivate_dependencyLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	main := repo(t, map[string]string{".gitignore": "node_modules/\n.desklet/\n", "app.js": "a\n"})
	gittest.Write(t, main, map[string]string{"node_modules/pkg/index.js": "code\n"})
	cp := filepath.Join(main, ".desklet", "worktrees", "tsk_1")
	gittest.Run(t, main, "worktree", "add", "-q", "-b", "desklet/task", cp)
	head := gittest.Run(t, main, "rev-parse", "HEAD^{tree}")

	target, ok := DependencyTarget(cp, "node_modules")
	require.True(t, ok)
	require.NoError(t, os.Symlink(target, filepath.Join(cp, "node_modules")))

	p, err := OpenPrivate(ctx, cp, t.TempDir(), head)
	require.NoError(t, err)
	tree, err := p.Snapshot(ctx)
	require.NoError(t, err)
	assert.Equal(t, head, tree, "the host's link is never part of the copy's changes")

	require.NoError(t, os.Symlink(filepath.Join(main, "app.js"), filepath.Join(cp, "lib")))
	tree, err = p.Snapshot(ctx)
	require.NoError(t, err)
	assert.NotEqual(t, head, tree, "a link the agent made is a change")
}
