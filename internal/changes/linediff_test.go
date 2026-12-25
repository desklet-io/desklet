package changes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestDiffLines(t *testing.T) {
	ten := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"

	tests := []struct {
		name           string
		a, b           string
		added, removed int
		hunks          string
	}{
		{name: "empty to text", a: "", b: "a\nb\n", added: 2, hunks: "@@ -0,0 +1,2 @@\n+a\n+b\n"},
		{name: "text to empty", a: "a\nb\n", b: "", removed: 2, hunks: "@@ -1,2 +0,0 @@\n-a\n-b\n"},
		{
			name: "one line changed", a: ten, b: strings.Replace(ten, "5\n", "five\n", 1), added: 1, removed: 1,
			hunks: "@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+five\n 6\n 7\n 8\n",
		},
		{
			name: "two changes far apart make two hunks", a: ten + ten, b: "x\n" + ten[2:] + ten[:len(ten)-3] + "y\n",
			added: 2, removed: 2,
			hunks: "@@ -1,4 +1,4 @@\n-1\n+x\n 2\n 3\n 4\n@@ -17,4 +17,4 @@\n 7\n 8\n 9\n-10\n+y\n",
		},
		{name: "a moved block", a: "a\nb\nc\nd\ne\n", b: "d\ne\na\nb\nc\n", added: 2, removed: 2},
		{
			name: "no trailing newline", a: "a\nb", b: "a\nc", added: 1, removed: 1,
			hunks: "@@ -1,2 +1,2 @@\n a\n-b\n\\ No newline at end of file\n+c\n\\ No newline at end of file\n",
		},
		{name: "a newline added at the end", a: "a", b: "a\n", added: 1, removed: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := diffLines([]byte(tc.a), []byte(tc.b))
			assert.Equal(t, tc.added, d.added)
			assert.Equal(t, tc.removed, d.removed)
			if tc.hunks != "" {
				assert.Equal(t, tc.hunks, string(d.hunks()))
			}
			assertNumstatMatchesGit(t, tc.a, tc.b, d)
		})
	}

	t.Run("a NUL byte is shown as a symbol and keeps the counts", func(t *testing.T) {
		d := diffLines([]byte("a\nb\n"), []byte("a\x00\nb\n"))
		assert.Equal(t, 1, d.added)
		assert.Equal(t, 1, d.removed)
		assert.Equal(t, "@@ -1,2 +1,2 @@\n-a\n+a\u2400\n b\n", string(d.hunks()))
	})

	t.Run("past the edit cap the file is wholly replaced", func(t *testing.T) {
		var a, b strings.Builder
		for i := range 3000 {
			a.WriteString("a" + strings.Repeat("x", i%7) + "\n")
			b.WriteString("b" + strings.Repeat("y", i%5) + "\n")
		}
		a.WriteString("same\n")
		b.WriteString("same\n")

		d := diffLines([]byte(a.String()), []byte(b.String()))
		assert.Equal(t, 3001, d.added)
		assert.Equal(t, 3001, d.removed)
	})
}

func assertNumstatMatchesGit(t *testing.T, a, b string, d lineDiff) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		return
	}
	gittest.Env(t)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), []byte(a), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b"), []byte(b), 0o600))
	out, _ := exec.Command("git", "diff", "--no-index", "--numstat", filepath.Join(dir, "a"), filepath.Join(dir, "b")).Output()

	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		assert.Zero(t, d.added+d.removed, "git sees no change")
		return
	}
	assert.Equal(t, []string{fields[0], fields[1]}, []string{strconv.Itoa(d.added), strconv.Itoa(d.removed)}, "numstat matches git")
}
