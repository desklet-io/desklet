package host

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestRunner_keepBranch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		script string
		// %[1]s is the agent, %[2]s the short start commit
		want string
	}{
		{name: "a checkout of another branch is undone", script: "#fake exec git checkout -q feature",
			want: "%[1]s switched to feature; Desklet put it back on the task's branch.|"},
		{name: "a detached HEAD is reattached", script: "#fake exec git checkout -q --detach",
			want: "%[1]s switched to commit %[2]s; Desklet put it back on the task's branch.|"},
		{name: "a reset of the task branch is undone", script: "#fake exec git reset -q HEAD~1",
			want: "%[1]s moved the task's branch; Desklet put it back.|"},
		{name: "a forced move of the task branch is undone",
			script: `#fake exec git update-ref "$(git symbolic-ref HEAD)" HEAD~1`,
			want:   "%[1]s moved the task's branch; Desklet put it back.|"},
		{name: "a copy on its branch is left alone", script: "#fake say done"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			gittest.Run(t, h.repo, "commit", "-q", "--allow-empty", "-m", "two")
			gittest.Run(t, h.repo, "branch", "feature")
			start := gittest.Run(t, h.repo, "rev-parse", "HEAD")

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_01ABCDEF", Title: "Work",
				Instruction: "#fake edit README.md mine\n" + tc.script + "\n#fake then say " + goodReport}}, true)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
			want := ""
			if tc.want != "" {
				want = fmt.Sprintf(tc.want, r.rt.Spec.Name, start[:shortSHA])
			}
			assert.Equal(t, want, eventTexts(t, v, "error"))

			assert.Equal(t, "refs/heads/"+r.rec.Branch, gittest.Run(t, r.rec.Worktree, "symbolic-ref", "HEAD"))
			assert.Equal(t, start, gittest.Run(t, h.repo, "rev-parse", "refs/heads/"+r.rec.Branch),
				"the task branch stays where Desklet left it")
			assert.Equal(t, "M README.md", gittest.Run(t, r.rec.Worktree, "status", "--porcelain"),
				"the agent's edit stays a change over the task branch")
			gittest.Run(t, h.repo, "checkout", "-q", "feature")
		})
	}
}

func TestRunner_keepBranch_leftByAnEndedRun(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	gittest.Run(t, h.repo, "commit", "-q", "--allow-empty", "-m", "two")
	start := gittest.Run(t, h.repo, "rev-parse", "HEAD")
	task := fakedesklet.StartTask{ID: "tsk_01ENDED", Title: "Work",
		Instruction: "#fake edit README.md mine\n#fake say " + goodReport}

	r, _ := h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)
	branch := "refs/heads/" + r.rec.Branch
	gittest.Run(t, h.repo, "update-ref", branch, start+"~1")

	r, run := h.start(t, fakedesklet.StartRun{Task: task, Attempt: 2}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Equal(t, r.rt.Spec.Name+" moved the task's branch; Desklet put it back.|", eventTexts(t, v, "error"))
	assert.Equal(t, start, gittest.Run(t, h.repo, "rev-parse", branch),
		"a move no after-turn check saw is undone against the tip Desklet recorded")
}

func TestRunner_keepBranch_freshCopyOverALeftRecord(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	task := fakedesklet.StartTask{ID: "tsk_01REMADE", Title: "Work",
		Instruction: "#fake edit README.md mine\n#fake say " + goodReport}

	r, _ := h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)
	gittest.Run(t, h.repo, "worktree", "remove", "--force", r.rec.Worktree)
	gittest.Run(t, h.repo, "branch", "-D", r.rec.Branch)
	gittest.Run(t, h.repo, "commit", "-q", "--allow-empty", "-m", "later")
	head := gittest.Run(t, h.repo, "rev-parse", "HEAD")

	task.Title = "Renamed"
	r, run := h.start(t, fakedesklet.StartRun{Task: task, Attempt: 2}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Empty(t, eventTexts(t, v, "error"), "a fresh copy is not blamed on the agent")
	assert.Equal(t, "refs/heads/"+r.rec.Branch, gittest.Run(t, r.rec.Worktree, "symbolic-ref", "HEAD"))
	assert.Contains(t, r.rec.Branch, "renamed", "the fresh copy keeps the branch it was made on")
	assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "refs/heads/"+r.rec.Branch),
		"the fresh branch stays at the commit it was made from")
}
