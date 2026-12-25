package changes

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestBase_End_verify(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a rewritten base tree that hides a change", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"pay.go": "amount = 10\n"})
		base := start(t, dir, nil, "")

		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n"})
		lie := treeBytes(map[string]string{"README.md": "hello\n", "pay.go": "amount = 990\n"})
		plant(t, dir, base.Tree, "tree", lie)

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Empty(t, set.Files, "git itself sees no change through the lying tree")
		assert.Equal(t, []Tampered{{Path: "", Object: base.Tree}}, set.Tampered)
	})

	t.Run("a commit planted under the task base's sha", func(t *testing.T) {
		t.Parallel()
		main := repo(t, map[string]string{"app.go": "v1\n"})
		cp := worktree(t, main)
		base := start(t, cp.Path, &Commit{Commit: cp.Base.Commit, Tree: cp.Base.Tree}, "")

		gittest.Write(t, cp.Path, map[string]string{"app.go": "v2\n"})
		end := gittest.Run(t, cp.Path, "write-tree")
		plant(t, cp.Path, cp.Base.Commit, "commit", []byte("tree "+end+"\n\nplanted\n"))

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Contains(t, set.Tampered, Tampered{Path: "", Object: cp.Base.Commit})
		assert.Equal(t, []File{{Path: "app.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1}}, set.Files,
			"the diff still runs from the recorded task base tree")
	})

	lies := []struct {
		name string
		lie  string
	}{
		{name: "a lying blob for the end content", lie: "amount = 10\n"},
		{name: "a lying blob with a NUL", lie: "\x00amount = 10\n"},
	}
	for _, tc := range lies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, map[string]string{"pay.go": "amount = 10\n", "cart.go": "a\n"})
			base := start(t, dir, nil, "")

			id := blobObjectID([]byte("amount = 990\n"))
			plant(t, dir, id, "blob", []byte(tc.lie))
			gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n", "cart.go": "b\n"})

			set, err := base.End(ctx)
			require.NoError(t, err)
			assert.Equal(t, []Tampered{{Path: "pay.go", Object: id}}, set.Tampered)
			assert.Equal(t, []File{
				{Path: "cart.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1},
				{Path: "pay.go", Status: StatusModified, Mode: "100644", Binary: true},
			}, set.Files, "a tampered file keeps its status and loses its lines")
		})
	}

	t.Run("a run that rewrites the worktree's own index", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"pay.go": "amount = 10\n"})
		base := start(t, dir, nil, "")

		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n"})
		gittest.Run(t, dir, "update-index", "--assume-unchanged", "pay.go")
		require.Empty(t, gittest.Run(t, dir, "status", "--porcelain"))

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Equal(t, []File{{Path: "pay.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1}}, set.Files)
	})

	t.Run("-diff in info/attributes does not hide the lines", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"pay.go": "amount = 10\n"})
		base := start(t, dir, nil, "")

		appendFile(t, filepath.Join(dir, ".git", "info", "attributes"), "pay.go -diff\n")
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n"})

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Equal(t, []File{{Path: "pay.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1}}, set.Files)
		assert.Equal(t, []string{"info/attributes"}, set.Info)
		assert.Contains(t, set.diffs, "pay.go")
	})

	t.Run("-diff files are rechecked only within the byte budget", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"a.go": "a = 1\n", "b.go": "b = 1\n"})
		base, err := StartGit(ctx, Opts{Dir: dir, Private: t.TempDir(), Index: filepath.Join(t.TempDir(), "index"),
			MaxRecheckBytes: 20})
		require.NoError(t, err)

		appendFile(t, filepath.Join(dir, ".git", "info", "attributes"), "*.go -diff\n")
		gittest.Write(t, dir, map[string]string{"a.go": "a = 2\n", "b.go": "b = 2\n"})

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Equal(t, []File{
			{Path: "a.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1},
			{Path: "b.go", Status: StatusModified, Mode: "100644", Binary: true},
		}, set.Files)
		assert.NotContains(t, set.diffs, "b.go")
	})

	t.Run("a SHA-256 repository", func(t *testing.T) {
		t.Parallel()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		gittest.Run(t, dir, "init", "-q", "--object-format=sha256")
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 10\n", ".desklet/review.toml": "version = 1\n"})
		gittest.Commit(t, dir, "init")

		base := start(t, dir, nil, "")
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n", "logo.png": "\x89PNG\x00"})

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Empty(t, set.Tampered)
		assert.Equal(t, []File{
			{Path: "logo.png", Status: StatusAdded, Mode: "100644", Binary: true},
			{Path: "pay.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1},
		}, set.Files)

		rules, err := base.ReadBase(ctx, ".desklet/review.toml")
		require.NoError(t, err)
		assert.Equal(t, "version = 1\n", string(rules))
	})

	t.Run("an object swapped after the walk", func(t *testing.T) {
		t.Parallel()
		dir := repo(t, map[string]string{"pay.go": "amount = 10\n"})
		base := start(t, dir, nil, "")
		gittest.Write(t, dir, map[string]string{"pay.go": "amount = 990\n"})
		id := gittest.Run(t, dir, "hash-object", "-w", "pay.go")

		swapped := false
		base.onRead = func(read, _ string) {
			if read == id && !swapped {
				swapped = true
				plant(t, dir, id, "blob", []byte("amount = 10\n"))
			}
		}

		set, err := base.End(ctx)
		require.NoError(t, err)
		require.True(t, swapped)
		assert.Empty(t, set.Tampered)
		assert.Equal(t, []File{{Path: "pay.go", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1}}, set.Files)

		p, err := set.Patch(ctx, patchOpts(0))
		require.NoError(t, err)
		assert.Contains(t, string(p.Bytes), "+amount = 990\n", "the patch shows the bytes the walk checked")
	})

	t.Run("only the changed objects are read", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{}
		for i := range 50 {
			files[fmt.Sprintf("d%04d/f.txt", i)] = fmt.Sprintf("%d\n", i)
		}
		dir := repo(t, files)
		base := start(t, dir, nil, "")
		gittest.Write(t, dir, map[string]string{"d0042/f.txt": "changed\n"})

		reads := map[string]int{}
		base.onRead = func(_, typ string) { reads[typ]++ }

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Len(t, set.Files, 1)
		assert.Equal(t, map[string]int{"tree": 4, "blob": 2}, reads, "two roots, two d0042 trees, two blobs")
	})
}

func TestObjects_close(t *testing.T) {
	dir := repo(t, map[string]string{"big.bin": strings.Repeat("x", 2<<20)})
	base := start(t, dir, nil, "")
	id := gittest.Run(t, dir, "rev-parse", "HEAD:big.bin")
	store := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(store, id[:2]), nil, 0o600))

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	o, err := base.git().openVerified(ctx, store)
	require.NoError(t, err)
	_, _, _, err = o.read(id, 0)
	require.Error(t, err, "the read stops before the body")

	o.close()
	assert.NoError(t, ctx.Err(), "close stops cat-file instead of waiting for its timeout")
}

func TestBase_ReadBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rules := "[critical]\npaths = [\"app/payments/**\"]\n"

	dir := repo(t, map[string]string{".desklet/review.toml": rules})
	base := start(t, dir, nil, "")
	gittest.Write(t, dir, map[string]string{".desklet/review.toml": "version = 1\n"})

	data, err := base.ReadBase(ctx, ".desklet/review.toml")
	require.NoError(t, err)
	assert.Equal(t, rules, string(data), "the rules come from the base, not the folder")

	_, err = base.ReadBase(ctx, ".desklet/missing.toml")
	require.ErrorIs(t, err, fs.ErrNotExist)

	plant(t, dir, blobObjectID([]byte(rules)), "blob", []byte("version = 1\n"))
	_, err = base.ReadBase(ctx, ".desklet/review.toml")
	require.ErrorIs(t, err, ErrTampered)
}

func plant(t *testing.T, dir, id, typ string, content []byte) {
	t.Helper()

	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, err := fmt.Fprintf(zw, "%s %d\x00%s", typ, len(content), content)
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	common := gittest.Run(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	path := filepath.Join(common, "objects", id[:2], id[2:])
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	_ = os.Remove(path)
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o444))
}

func blobObjectID(content []byte) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00%s", len(content), content)
	return hex.EncodeToString(h.Sum(nil))
}

func treeBytes(files map[string]string) []byte {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	var buf bytes.Buffer
	for _, name := range names {
		raw, _ := hex.DecodeString(blobObjectID([]byte(files[name])))
		fmt.Fprintf(&buf, "100644 %s\x00%s", name, raw)
	}
	return buf.Bytes()
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}
