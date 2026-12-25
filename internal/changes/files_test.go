package changes

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJoinFiles(t *testing.T) {
	names, err := parseNameStatus([]byte("M\x00a.go\x00R087\x00old name.txt\x00new name.txt\x00T\x00link\x00A\x00img.png\x00"))
	require.NoError(t, err)
	stats, err := parseNumStat([]byte("3\t1\ta.go\x002\t0\t\x00old name.txt\x00new name.txt\x001\t1\tlink\x00-\t-\timg.png\x00"))
	require.NoError(t, err)

	files, err := joinFiles(names, stats)
	require.NoError(t, err)
	assert.Equal(t, []File{
		{Path: "a.go", Status: StatusModified, Added: 3, Removed: 1},
		{Path: "new name.txt", OldPath: "old name.txt", Status: StatusRenamed, Added: 2},
		{Path: "link", Status: StatusModified, Added: 1, Removed: 1},
		{Path: "img.png", Status: StatusAdded, Binary: true},
	}, files)

	files, err = joinFiles(names[:3], append(stats[:1:1], stats[2]))
	require.NoError(t, err)
	assert.Equal(t, File{Path: "new name.txt", OldPath: "old name.txt", Status: StatusRenamed}, files[1],
		"an entry numstat left out keeps its status")

	_, err = joinFiles(names[:1], stats[1:2])
	require.Error(t, err, "two outputs out of step are never joined")
}

func TestCleanPaths(t *testing.T) {
	long := strings.Repeat("d/", 600) + "f"
	files, skipped := cleanPaths([]File{
		{Path: "ok.txt"},
		{Path: long},
		{Path: "caf\xe9.txt"},
		{Path: "caf\xea.txt"},
		{Path: strings.Repeat("a\xff", 400)},
	})

	assert.Equal(t, []File{{Path: "ok.txt"}, {Path: "caf�.txt"}}, files, "Desklet refuses a repeated or long path")
	assert.Equal(t, 3, skipped)
}
