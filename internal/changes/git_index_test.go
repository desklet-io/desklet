package changes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestStartGit_persistentIndex(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the counting filter is a POSIX shell line")
	}

	files := map[string]string{".gitattributes": "*.txt filter=count\n"}
	for i := range 20 {
		files[fmt.Sprintf("f%02d.txt", i)] = fmt.Sprintf("%d\n", i)
	}
	dir := repo(t, files)
	counter := filepath.Join(t.TempDir(), "hashed")
	gittest.Run(t, dir, "config", "filter.count.clean", fmt.Sprintf("sh -c 'echo %%f >> %q; cat'", counter))

	past := time.Now().Add(-time.Hour)
	for name := range files {
		require.NoError(t, os.Chtimes(filepath.Join(dir, name), past, past))
	}
	index := filepath.Join(t.TempDir(), "index")

	start(t, dir, nil, index)
	assert.Len(t, hashed(t, counter), 20, "the first start hashes every file")

	require.NoError(t, os.Remove(counter))
	gittest.Write(t, dir, map[string]string{"f03.txt": "changed\n"})
	start(t, dir, nil, index)
	assert.Equal(t, []string{"f03.txt"}, hashed(t, counter), "the second start hashes only the touched file")
}

func TestStartGit_persistentIndexUntracked(t *testing.T) {
	t.Parallel()
	dir := repo(t, map[string]string{"app.go": "package app\n"})
	gittest.Write(t, dir, map[string]string{"notes.txt": "mine\n"})
	past := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "notes.txt"), past, past))
	index := filepath.Join(t.TempDir(), "index")

	start(t, dir, nil, index)

	base := start(t, dir, nil, index)
	gittest.Write(t, dir, map[string]string{"app.go": "package app\n\nvar x = 1\n"})
	set, err := base.End(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []File{{Path: "app.go", Status: StatusModified, Mode: "100644", Added: 2}}, set.Files,
		"the second run compares although the first run's objects are gone")
}

func TestStartGit_concurrentIndex(t *testing.T) {
	t.Parallel()
	dir := repo(t, map[string]string{"app.go": "package app\n"})
	index := filepath.Join(t.TempDir(), "index")

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := StartGit(context.Background(), Opts{Dir: dir, Private: t.TempDir(), Index: index})
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	entries, err := os.ReadDir(filepath.Dir(index))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temporary file is left behind")

	base := start(t, dir, nil, index)
	gittest.Write(t, dir, map[string]string{"app.go": "package app\n\nvar x = 1\n"})
	set, err := base.End(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []File{{Path: "app.go", Status: StatusModified, Mode: "100644", Added: 2}}, set.Files)
}

func hashed(t *testing.T, counter string) []string {
	t.Helper()

	data, err := os.ReadFile(counter)
	require.NoError(t, err)
	names := strings.Fields(string(data))
	slices.Sort(names)
	return slices.Compact(names)
}
