package forge

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/gitops"
)

const fakeGH = `#!/bin/sh
echo "$*" >> "$FAKE_GH/calls"
case "$1 $2" in
"auth status") exit "$(cat "$FAKE_GH/auth")" ;;
"pr list") cat "$FAKE_GH/list" ;;
"pr view") cat "$FAKE_GH/view" ;;
"api graphql") cat "$FAKE_GH/comments" ;;
"run view") cat "$FAKE_GH/log" ;;
"pr create")
  for a in "$@"; do case "$a" in --body-file=*) cp "${a#--body-file=}" "$FAKE_GH/body" ;; esac; done
  echo "Creating pull request"
  echo "https://github.com/o/r/pull/7" ;;
esac
`

type fake struct {
	t   *testing.T
	dir string
}

// withGit keeps git on PATH beside the fake gh and the shell tools it uses
func newFake(t *testing.T, withGit bool) fake {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake gh is a shell script")
	}

	dir, bin := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o700))
	path := strings.Join([]string{bin, "/usr/bin", "/bin"}, string(os.PathListSeparator))
	if withGit {
		git, err := exec.LookPath("git")
		require.NoError(t, err)
		path += string(os.PathListSeparator) + filepath.Dir(git)
	}
	t.Setenv("PATH", path)
	t.Setenv("FAKE_GH", dir)

	f := fake{t: t, dir: dir}
	f.set("auth", "0")
	f.set("list", "[]")
	return f
}

func (f fake) set(name, value string) {
	require.NoError(f.t, os.WriteFile(filepath.Join(f.dir, name), []byte(value), 0o600))
}

func (f fake) calls() []string {
	b, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(f.t, err)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestGitHub_Status(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		newFake(t, false)
		t.Setenv("PATH", t.TempDir())
		assert.Equal(t, StateMissing, NewGitHub(GitHubOpts{}).Status(t.Context()))
	})

	t.Run("signed out is cached for a minute, ready for ten", func(t *testing.T) {
		f := newFake(t, false)
		now := time.Now()
		g := NewGitHub(GitHubOpts{Now: func() time.Time { return now }})

		f.set("auth", "1")
		assert.Equal(t, StateSignedOut, g.Status(t.Context()))

		f.set("auth", "0")
		now = now.Add(50 * time.Second)
		assert.Equal(t, StateSignedOut, g.Status(t.Context()))
		assert.Len(t, f.calls(), 1)

		now = now.Add(20 * time.Second)
		assert.Equal(t, StateReady, g.Status(t.Context()))
		assert.Len(t, f.calls(), 2)

		f.set("auth", "1")
		now = now.Add(9 * time.Minute)
		assert.Equal(t, StateReady, g.Status(t.Context()))
		assert.Len(t, f.calls(), 2)
	})
}

func TestGitHub_FindOpen(t *testing.T) {
	f := newFake(t, false)
	g := NewGitHub(GitHubOpts{})

	pr, err := g.Find(t.Context(), "git@github.com:o/r.git", "feature", "main")
	require.NoError(t, err)
	assert.Nil(t, pr)

	f.set("list", `[{"url":"https://github.com/o/r/pull/3","number":3}]`)
	pr, err = g.Find(t.Context(), "https://github.com/o/r", "feature", "main")
	require.NoError(t, err)
	assert.Equal(t, &PR{URL: "https://github.com/o/r/pull/3", Number: 3}, pr)

	pr, err = g.Open(t.Context(), "ssh://git@github.com/o/r.git", Spec{Head: "feature", Base: "main",
		Title: "--fix the `lease`", Body: "Body; $(touch nope)\n"})
	require.NoError(t, err)
	assert.Equal(t, &PR{URL: "https://github.com/o/r/pull/7", Number: 7}, pr)

	body, err := os.ReadFile(filepath.Join(f.dir, "body"))
	require.NoError(t, err)
	assert.Equal(t, "Body; $(touch nope)\n", string(body))

	calls := f.calls()
	require.Len(t, calls, 3)
	assert.Equal(t, "pr list --repo o/r --head=feature --base=main --state open --json url,number --limit 1", calls[0])
	assert.True(t, strings.HasPrefix(calls[2], "pr create --repo o/r --head=feature --base=main --title=--fix the `lease`"))

	_, err = g.Find(t.Context(), "https://gitlab.com/o/r.git", "feature", "main")
	require.ErrorIs(t, err, ErrNotGitHub)
	assert.Len(t, f.calls(), 3)
}

func TestGitHub_View(t *testing.T) {
	f := newFake(t, false)
	g := NewGitHub(GitHubOpts{})

	f.set("view", `{"state":"OPEN","mergeable":"CONFLICTING","reviewDecision":"CHANGES_REQUESTED",
		"headRefOid":"abc","statusCheckRollup":[{"__typename":"CheckRun","name":"test","status":"COMPLETED",
		"conclusion":"FAILURE","detailsUrl":"https://github.com/o/r/actions/runs/42/job/7"}]}`)
	f.set("comments", `{"data":{"repository":{"pullRequest":{"reviews":{"nodes":[
		{"id":"R1","state":"CHANGES_REQUESTED","body":"Rename it","author":{"__typename":"User","login":"ana"}},
		{"id":"R2","state":"COMMENTED","body":"Summary by a review bot","author":{"__typename":"Bot","login":"coderabbitai"}}]},
		"comments":{"nodes":[
		{"id":"C1","body":"Preview is ready","author":{"__typename":"Bot","login":"vercel"}},
		{"id":"C2","body":"Also update the docs","author":{"__typename":"User","login":"bo"}},
		{"id":"C3","body":"left by a deleted account","author":null}]}}}}}`)
	v, err := g.View(t.Context(), "git@github.com:o/r.git", 3)
	require.NoError(t, err)
	assert.Equal(t, "CONFLICTING", v.Mergeable)
	require.Len(t, v.Checks, 1)
	assert.Equal(t, "FAILURE", v.Checks[0].Conclusion)
	require.Len(t, v.Reviews, 1, "a bot's review is not feedback to fix")
	assert.Equal(t, "ana", v.Reviews[0].Author.Login)
	assert.Equal(t, "CHANGES_REQUESTED", v.Reviews[0].State)
	require.Len(t, v.Comments, 1, "a bot's comment is not feedback to fix")
	assert.Equal(t, "bo", v.Comments[0].Author.Login)

	f.set("log", strings.Repeat("x", MaxFailedLog)+"the end")
	log, err := g.FailedLog(t.Context(), "git@github.com:o/r.git", 42)
	require.NoError(t, err)
	assert.Len(t, log, MaxFailedLog, "only the end of the log is kept")
	assert.True(t, strings.HasSuffix(log, "the end"))

	f.set("log", "short \xff log")
	log, err = g.FailedLog(t.Context(), "git@github.com:o/r.git", 42)
	require.NoError(t, err)
	assert.Equal(t, "short  log", log, "invalid UTF-8 would grow past the server's byte limit once decoded")

	assert.Equal(t, []string{
		"pr view 3 --repo o/r --json state,mergeable,reviewDecision,statusCheckRollup",
		"api graphql -f query=" + prNotesQuery + " -f owner=o -f name=r -F number=3",
		"run view 42 --repo o/r --log-failed",
		"run view 42 --repo o/r --log-failed",
	}, f.calls())
}

func TestRepository(t *testing.T) {
	tests := []struct {
		remote string
		want   string
	}{
		{remote: "https://github.com/o/r.git", want: "o/r"},
		{remote: "https://GitHub.com/o/r/", want: "o/r"},
		{remote: "ssh://git@github.com/o/r.git", want: "o/r"},
		{remote: "git@github.com:o/r.git", want: "o/r"},
		{remote: "http://github.com/o/r.git"},
		{remote: "https://github.com.evil.example/o/r.git"},
		{remote: "git@gitlab.com:o/r.git"},
		{remote: "https://github.com/o/r/extra"},
		{remote: "https://github.com/-o/r"},
	}
	for _, tt := range tests {
		t.Run(tt.remote, func(t *testing.T) {
			got, err := Repository(tt.remote)
			if tt.want == "" {
				require.ErrorIs(t, err, ErrNotGitHub)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRequest(t *testing.T) {
	f := newFake(t, true)
	r := gittest.Repo(t, true)
	gittest.Run(t, r, "remote", "add", "origin", "git@github.com:o/r.git")
	gittest.Run(t, r, "config", "branch.master.remote", "origin")
	gittest.Run(t, r, "config", "branch.master.merge", "refs/heads/main")
	spec := RequestSpec{Repo: r, Head: "feature", Base: "master", Title: "Fix", Body: "Body"}

	t.Run("an open pull request is the result, none found opens one with the remote names", func(t *testing.T) {
		f.set("list", `[{"url":"https://github.com/o/r/pull/3","number":3}]`)
		pr, err := Request(t.Context(), NewGitHub(GitHubOpts{}), gitops.New(gitops.Opts{}), spec)
		require.NoError(t, err)
		assert.Equal(t, 3, pr.Number)
		assert.Equal(t, []string{"pr list --repo o/r --head=feature --base=main --state open --json url,number --limit 1"},
			f.calls())

		f.set("list", "[]")
		pr, err = Request(t.Context(), NewGitHub(GitHubOpts{}), gitops.New(gitops.Opts{}), spec)
		require.NoError(t, err)
		assert.Equal(t, 7, pr.Number)
		assert.True(t, strings.HasPrefix(f.calls()[2], "pr create --repo o/r --head=feature --base=main "))
	})

	t.Run("head and base on two remotes refuse before gh runs", func(t *testing.T) {
		calls := len(f.calls())
		gittest.Run(t, r, "remote", "add", "fork", "git@github.com:me/r.git")
		gittest.Run(t, r, "config", "branch.feature.remote", "fork")
		gittest.Run(t, r, "config", "branch.feature.merge", "refs/heads/feature")

		_, err := Request(t.Context(), NewGitHub(GitHubOpts{}), gitops.New(gitops.Opts{}), spec)
		require.ErrorIs(t, err, ErrTwoRemotes)
		assert.Len(t, f.calls(), calls)
	})
}
