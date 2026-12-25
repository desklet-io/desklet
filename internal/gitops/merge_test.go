package gitops

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func mergeRepo(t *testing.T) string {
	t.Helper()

	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "config", "user.name", "Person")
	gittest.Run(t, repo, "config", "user.email", "person@example.com")
	return repo
}

func onBranch(t *testing.T, repo, branch, from string, files map[string]string, remove ...string) string {
	t.Helper()

	if from != "" {
		gittest.Run(t, repo, "checkout", "-q", "-b", branch, from)
	} else {
		gittest.Run(t, repo, "checkout", "-q", branch)
	}
	gittest.Write(t, repo, files)
	for _, p := range remove {
		gittest.Run(t, repo, "rm", "-q", p)
	}
	sha := gittest.Commit(t, repo, "on "+branch)
	gittest.Run(t, repo, "checkout", "-q", "master")
	return sha
}

func commitCount(t *testing.T, repo string) string {
	t.Helper()
	return gittest.Run(t, repo, "rev-list", "--all", "--count")
}

func TestGit_Merge(t *testing.T) {
	t.Parallel()
	g := New(Opts{})

	t.Run("a target that has not moved fast-forwards", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		old := gittest.Run(t, repo, "rev-parse", "master")
		src := onBranch(t, repo, taskBranch, "master", map[string]string{"b.txt": "agent\n"})

		res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
		require.NoError(t, err)
		assert.Equal(t, MergeResult{Old: old, New: src, FastForward: true}, res)
		assert.Equal(t, old, gittest.Run(t, repo, "rev-parse", "master"))
	})

	t.Run("a moved target gets a merge commit and a resumed step makes no second one", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		src := onBranch(t, repo, taskBranch, "master", map[string]string{"b.txt": "agent\n"})
		old := onBranch(t, repo, "master", "", map[string]string{"c.txt": "mine\n"})

		res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Message: "Merge the notes",
			Task: true})
		require.NoError(t, err)
		require.Nil(t, res.Conflicts)
		assert.False(t, res.FastForward)
		assert.Equal(t, old+" "+src+"|Person <person@example.com>|Merge the notes",
			gittest.Run(t, repo, "show", "-s", "--format=%P|%an <%ae>|%B", res.New))
		assert.Equal(t, "README.md\nb.txt\nc.txt", gittest.Run(t, repo, "ls-tree", "--name-only", res.New))

		require.NoError(t, g.MoveRef(t.Context(), Move{Repo: repo, Branch: "master", New: res.New, Old: old,
			Store: t.TempDir()}))
		count := commitCount(t, repo)
		again, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
		require.NoError(t, err)
		assert.Equal(t, MergeResult{Old: res.New, New: res.New, AtNew: true}, again)
		assert.Equal(t, count, commitCount(t, repo))
	})

	t.Run("a copy that started on another branch refuses with the count", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		other := onBranch(t, repo, "feature/other", "master", map[string]string{"o.txt": "other\n"})
		src := onBranch(t, repo, taskBranch, other, map[string]string{"b.txt": "agent\n"})

		_, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true,
			BaseBranch: "feature/other"})
		var extra *ExtraCommitsError
		require.ErrorAs(t, err, &extra)
		assert.Equal(t, ExtraCommitsError{Count: 2, BaseBranch: "feature/other"}, *extra)
	})

	t.Run("a target named in another case is not the branch", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		old := gittest.Run(t, repo, "rev-parse", "master")
		src := onBranch(t, repo, taskBranch, "master", map[string]string{"b.txt": "agent\n"})

		_, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "Master", Source: src, Task: true})
		require.ErrorIs(t, err, ErrNoBranch)
		_, err = g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "Master", Source: src, Task: true, NewBranch: true})
		require.ErrorIs(t, err, ErrExists)
		assert.Equal(t, old, gittest.Run(t, repo, "for-each-ref", "--format=%(objectname)", "refs/heads/master"))
	})
}

func TestGit_Merge_newBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(t *testing.T, repo, sha string) string
		wantErr error
	}{
		{"new", func(_ *testing.T, _, _ string) string { return "feature/new" }, nil},
		{"resumed at the same commit", func(t *testing.T, repo, sha string) string {
			gittest.Run(t, repo, "branch", "feature/new", sha)
			return "feature/new"
		}, nil},
		{"exists elsewhere", func(t *testing.T, repo, _ string) string {
			gittest.Run(t, repo, "branch", "feature/old", "HEAD~1")
			return "feature/old"
		}, ErrExists},
		{"an unborn HEAD points at it", func(t *testing.T, repo, _ string) string {
			wt := filepath.Join(t.TempDir(), "orphan")
			gittest.Run(t, repo, "worktree", "add", "-q", "--orphan", "-b", "feature/unborn", wt)
			return "feature/unborn"
		}, ErrExists},
		{"a task branch", func(_ *testing.T, _, _ string) string { return "desklet/task-abc123" }, ErrBadBranch},
		{"differs only in case from a branch at the same commit", func(_ *testing.T, _, _ string) string {
			return "Master"
		}, ErrExists},
		{"differs only in case from a packed branch", func(t *testing.T, repo, _ string) string {
			gittest.Run(t, repo, "branch", "feature/old", "HEAD~1")
			gittest.Run(t, repo, "pack-refs", "--all")
			return "feature/OLD"
		}, ErrExists},
		{"a folder differs only in case", func(t *testing.T, repo, _ string) string {
			gittest.Run(t, repo, "branch", "feature/old", "HEAD~1")
			return "Feature/new"
		}, ErrExists},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := gittest.Repo(t, true)
			sha := gittest.Commit(t, repo, "second")
			name := tt.prepare(t, repo, sha)
			g := New(Opts{})

			refs := gittest.Run(t, repo, "for-each-ref")
			res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: name, Source: sha, Task: true, NewBranch: true})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, refs, gittest.Run(t, repo, "for-each-ref"), "no branch is created or moved")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, MergeResult{New: sha, FastForward: true, AtNew: true}, res)

			tip, err := g.Resolve(t.Context(), repo, name)
			require.NoError(t, err)
			assert.Equal(t, sha, tip)
		})
	}
}

func TestGit_Merge_conflicts(t *testing.T) {
	t.Parallel()
	repo := mergeRepo(t)
	large := strings.Repeat("x", maxTextFile) + "\n"
	gittest.Write(t, repo, map[string]string{
		"crlf.txt": "\ufeffone\r\ntwo\r\n", "latin.txt": "caf\xe9\n", "gone.txt": "a\n", "large.txt": large,
		"budget1.txt": "a\n", "z.txt": "a\n", "moved.txt": "moved\n",
	})
	gittest.Commit(t, repo, "files")
	src := onBranch(t, repo, taskBranch, "master", map[string]string{
		"crlf.txt": "\ufeffone\r\nagent\r\n", "latin.txt": "agent\xe9\n", "large.txt": large + "agent\n",
		"budget1.txt": "agent\n", "z.txt": "agent\n", "agent-moved.txt": "moved\n",
	}, "gone.txt", "moved.txt")
	old := onBranch(t, repo, "master", "", map[string]string{
		"crlf.txt": "\ufeffone\r\nmine\r\n", "latin.txt": "mine\xe9\n", "gone.txt": "mine\n", "large.txt": large + "mine\n",
		"budget1.txt": "mine\n", "z.txt": "mine\n", "mine-moved.txt": "moved\n",
	}, "moved.txt")
	g := New(Opts{})
	g.budget = 60

	res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
	require.NoError(t, err)
	require.NotNil(t, res.Conflicts)
	assert.Equal(t, old, res.Conflicts.Target)
	assert.Equal(t, src, res.Conflicts.Source)
	assert.Equal(t, old, gittest.Run(t, repo, "rev-parse", "master"))

	kinds := map[string]string{}
	var budget1 Side
	for _, f := range res.Conflicts.Files {
		kinds[f.Path] = fmt.Sprintf("%s %s %v", f.Kind, f.EOL, f.BOM)
		if f.Path == "budget1.txt" {
			budget1 = f.Target
		}
	}
	assert.Equal(t, map[string]string{
		"agent-moved.txt": "deleted  false",
		"mine-moved.txt":  "deleted  false",
		"budget1.txt":     "text lf false",
		"crlf.txt":        "text crlf true",
		"gone.txt":        "deleted  false",
		"large.txt":       "large  false",
		"latin.txt":       "binary  false",
		"z.txt":           "large  false",
	}, kinds)
	assert.Equal(t, Side{Mode: modeFile, ID: gittest.Run(t, repo, "rev-parse", old+":budget1.txt"), Size: 5}, budget1)
}

func TestGit_WriteResolution(t *testing.T) {
	t.Parallel()
	repo := mergeRepo(t)
	gittest.Write(t, repo, map[string]string{"crlf.txt": "\ufeffone\r\ntwo\r\n", "pic.bin": "\x00base"})
	gittest.Commit(t, repo, "files")
	src := onBranch(t, repo, taskBranch, "master", map[string]string{"crlf.txt": "\ufeffone\r\nagent\r\n",
		"pic.bin": "\x00agent"})
	old := onBranch(t, repo, "master", "", map[string]string{"crlf.txt": "\ufeffone\r\nmine\r\n", "pic.bin": "\x00mine"})
	g := New(Opts{})
	res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
	require.NoError(t, err)
	require.NotNil(t, res.Conflicts)

	t.Run("each path is taken as chosen, the text keeping its line endings and BOM", func(t *testing.T) {
		sha, err := g.WriteResolution(t.Context(), repo, res.Conflicts, Resolution{
			Take:    map[string]string{"crlf.txt": TakeResult, "pic.bin": TakeSource},
			Results: map[string][]byte{"crlf.txt": []byte("one\nmine and agent\n")},
			Message: "Merge the notes",
		})
		require.NoError(t, err)
		assert.Equal(t, old+" "+src, gittest.Run(t, repo, "show", "-s", "--format=%P", sha))
		text, err := g.exec(t.Context(), repo, call{raw: true}, "cat-file", "blob", sha+":crlf.txt")
		require.NoError(t, err)
		assert.Equal(t, "\ufeffone\r\nmine and agent\r\n", text)
		pic, err := g.exec(t.Context(), repo, call{raw: true}, "cat-file", "blob", sha+":pic.bin")
		require.NoError(t, err)
		assert.True(t, bytes.Equal([]byte("\x00agent"), []byte(pic)))
	})

	tests := []struct {
		name string
		take map[string]string
		want error
	}{
		{"a path outside the set", map[string]string{"crlf.txt": TakeTarget, "pic.bin": TakeTarget, "x": TakeTarget},
			ErrOutsideSet},
		{"a path left out", map[string]string{"crlf.txt": TakeTarget}, ErrUnresolved},
		{"a result for a binary file", map[string]string{"crlf.txt": TakeTarget, "pic.bin": TakeResult}, ErrNoResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := g.WriteResolution(t.Context(), repo, res.Conflicts, Resolution{Take: tt.take})
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestGit_Merge_hooksNeverRun(t *testing.T) {
	t.Parallel()
	repo := mergeRepo(t)
	gittest.Write(t, repo, map[string]string{"a.txt": "one\n"})
	gittest.Commit(t, repo, "files")
	src := onBranch(t, repo, taskBranch, "master", map[string]string{"a.txt": "agent\n"})
	old := onBranch(t, repo, "master", "", map[string]string{"c.txt": "mine\n"})
	marker := markerHooks(t, repo)
	g := New(Opts{})

	res, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
	require.NoError(t, err)
	require.NoError(t, g.MoveRef(t.Context(), Move{Repo: repo, Branch: "master", New: res.New, Old: old,
		Store: t.TempDir()}))

	_, err = os.Stat(marker)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestGit_Merge_attributes(t *testing.T) {
	t.Parallel()
	repo := mergeRepo(t)
	gittest.Write(t, repo, map[string]string{"a.txt": "one\n"})
	gittest.Commit(t, repo, "files")
	src := onBranch(t, repo, taskBranch, "master", map[string]string{".gitattributes": "a.txt merge=mark\n",
		"a.txt": "agent\n"})
	onBranch(t, repo, "master", "", map[string]string{"a.txt": "mine\n"})
	gittest.Run(t, repo, "checkout", "-q", taskBranch)
	marker := gittest.Filters(t, repo)

	res, err := New(Opts{}).Merge(t.Context(), MergeSpec{Repo: repo, Target: "master", Source: src, Task: true})
	require.NoError(t, err)
	require.NotNil(t, res.Conflicts)
	assert.NoFileExists(t, marker, "the agent's .gitattributes picked the person's merge driver")
}
