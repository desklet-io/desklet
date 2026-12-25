package host

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const recordingGH = `#!/bin/sh
echo "$*" >> "$FAKE_GH/calls"
case "$1 $2" in
"pr view") cat "$FAKE_GH/view" ;;
"api graphql") cat "$FAKE_GH/comments" ;;
"run view") echo "FAIL TestHero" ;;
*) exit 1 ;;
esac
`

type postedPRs struct {
	reports []hostapi.PRReport
	err     error
}

func (p *postedPRs) PullRequest(_ context.Context, _ string, req hostapi.PRReport) error {
	if p.err != nil {
		return p.err
	}
	p.reports = append(p.reports, req)
	return nil
}

type prWatchEnv struct {
	t      *testing.T
	gh     string
	dir    *hoststate.Dir
	posted *postedPRs
	w      *prWatch
	now    time.Time
}

func newPRWatchEnv(t *testing.T) *prWatchEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake gh is a shell script")
	}

	gh, bin := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(recordingGH), 0o700))
	t.Setenv("PATH", strings.Join([]string{bin, "/usr/bin", "/bin"}, string(os.PathListSeparator)))
	t.Setenv("FAKE_GH", gh)

	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	e := &prWatchEnv{t: t, gh: gh, dir: dir, posted: &postedPRs{}, now: time.Now()}
	e.w = &prWatch{dir: dir, forge: forge.NewGitHub(forge.GitHubOpts{}), api: e.posted,
		log: slog.New(slog.DiscardHandler), now: func() time.Time { return e.now }}

	require.NoError(t, dir.SavePR(hoststate.PullRequest{Delivery: "dlv_aaaaaaaaaaaa", Folder: "/work/site",
		Remote: "git@github.com:o/r.git", Number: 7, OpenedAt: e.now}))
	return e
}

func (e *prWatchEnv) view(state, conclusion string, comments ...string) {
	e.t.Helper()

	notes := make([]string, 0, len(comments))
	for i, body := range comments {
		notes = append(notes, fmt.Sprintf(`{"id":"C%d","author":{"__typename":"User","login":"ana"},"body":%q}`, i, body))
	}
	view := fmt.Sprintf(`{"state":%q,"mergeable":"MERGEABLE","reviewDecision":"","headRefOid":"abc",
		"statusCheckRollup":[{"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":%q,
		"detailsUrl":"https://github.com/o/r/actions/runs/42/job/1"}],"reviews":[]}`, state, conclusion)
	require.NoError(e.t, os.WriteFile(filepath.Join(e.gh, "view"), []byte(view), 0o600))

	list := fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"comments":{"nodes":[%s]}}}}}`, strings.Join(notes, ","))
	require.NoError(e.t, os.WriteFile(filepath.Join(e.gh, "comments"), []byte(list), 0o600))
}

func (e *prWatchEnv) calls() []string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.gh, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(e.t, err)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (e *prWatchEnv) watched() int {
	e.t.Helper()
	list, err := e.dir.PRs()
	require.NoError(e.t, err)
	return len(list)
}

func TestPRWatch_check(t *testing.T) {
	t.Run("only changes are reported, and a merge ends the watch", func(t *testing.T) {
		e := newPRWatchEnv(t)

		e.view("OPEN", "FAILURE")
		e.w.check(t.Context())
		require.Len(t, e.posted.reports, 1)
		first := e.posted.reports[0]
		assert.Equal(t, hostapi.PRChecks{State: "failure", Failed: []string{"test"}}, first.Checks)
		assert.Equal(t, "FAIL TestHero", first.Log)

		e.w.check(t.Context())
		assert.Len(t, e.posted.reports, 1, "nothing changed, nothing is sent")

		e.view("OPEN", "FAILURE", "Rename the helper")
		e.w.check(t.Context())
		require.Len(t, e.posted.reports, 2)
		assert.Equal(t, []hostapi.PRComment{{Author: "ana", Body: "Rename the helper"}}, e.posted.reports[1].Comments)
		assert.Empty(t, e.posted.reports[1].Log, "the log is read only when the checks change")

		e.view("OPEN", "FAILURE", "Rename the helper", "And the test")
		e.w.check(t.Context())
		require.Len(t, e.posted.reports, 3)
		assert.Equal(t, []hostapi.PRComment{{Author: "ana", Body: "And the test"}}, e.posted.reports[2].Comments,
			"a comment is sent once")

		e.view("MERGED", "SUCCESS", "Rename the helper", "And the test")
		e.w.check(t.Context())
		require.Len(t, e.posted.reports, 4)
		assert.Equal(t, "merged", e.posted.reports[3].State)
		assert.Zero(t, e.watched(), "a merged pull request is no longer watched")

		calls := len(e.calls())
		e.w.check(t.Context())
		assert.Len(t, e.calls(), calls)

		for _, c := range e.calls() {
			assert.True(t, strings.HasPrefix(c, "pr view ") || strings.HasPrefix(c, "run view ") ||
				strings.HasPrefix(c, "api graphql -f query=query("),
				"the watch only reads: %s", c)
		}
	})

	t.Run("after 14 days the watch stops without asking GitHub", func(t *testing.T) {
		e := newPRWatchEnv(t)
		e.now = e.now.Add(prWatchFor + time.Minute)

		e.w.check(t.Context())
		assert.Zero(t, e.watched())
		assert.Empty(t, e.calls())
	})

	t.Run("a pull request Desklet no longer follows is dropped", func(t *testing.T) {
		e := newPRWatchEnv(t)
		e.posted.err = fmt.Errorf("post: %w", hostapi.ErrNotWaiting)

		e.view("OPEN", "FAILURE")
		e.w.check(t.Context())
		assert.Zero(t, e.watched())
	})
}

func TestPRReport_seen(t *testing.T) {
	t.Parallel()

	v := &forge.PRView{State: "OPEN"}
	for i := range 600 {
		v.Comments = append(v.Comments, forge.PRNote{ID: fmt.Sprintf("c%d", i), Body: "note"})
	}

	rep, seen := prReport(v, []string{"gone"})
	assert.Len(t, rep.Comments, maxPRComments)
	assert.Len(t, seen, 600, "a note gh no longer shows is forgotten, every shown one is kept")

	rep, _ = prReport(v, seen)
	assert.Empty(t, rep.Comments, "a busy pull request never sends its old comments again")

	approved := &forge.PRView{State: "OPEN", Reviews: []forge.PRNote{{ID: "r1", State: "APPROVED", Body: "LGTM"}}}
	rep, _ = prReport(approved, nil)
	assert.Empty(t, rep.Comments, "an approval asks for no work")
}

func TestFitPRReport(t *testing.T) {
	t.Parallel()

	wide := strings.Repeat("😀", maxPRCommentBody)
	rep := hostapi.PRReport{State: prOpen, Checks: hostapi.PRChecks{State: "failure", Failed: []string{"test"}},
		Review: "none", Log: "panic\x00here"}
	for i := range maxPRComments {
		rep.Comments = append(rep.Comments, hostapi.PRComment{Author: "ann", Body: strconv.Itoa(i) + wide})
	}
	rep.Comments = append(rep.Comments, hostapi.PRComment{Author: "bob", Body: "\x00"})

	got := fitPRReport(rep)
	data, err := hostapi.Marshal(got)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(data), hostapi.MaxPRBody, "Desklet refuses a larger body and the watch would end")
	assert.Equal(t, "panichere", got.Log)
	require.NotEmpty(t, got.Comments)
	assert.Less(t, len(got.Comments), maxPRComments)
	assert.True(t, strings.HasPrefix(got.Comments[len(got.Comments)-1].Body, strconv.Itoa(maxPRComments-1)),
		"the newest comments are kept")
}
