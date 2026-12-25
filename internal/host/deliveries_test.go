package host

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/sandbox"
)

type prForge struct {
	fakeForge
	mu     sync.Mutex
	found  *forge.PR
	opened []forge.Spec
}

func (f *prForge) Find(context.Context, string, string, string) (*forge.PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.found, nil
}

func (f *prForge) Open(_ context.Context, _ string, spec forge.Spec) (*forge.PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, spec)
	return &forge.PR{URL: "https://github.com/octo/site/pull/7", Number: 7}, nil
}

func deliverySupervisor(t *testing.T, h *harness, f forge.Forge) *Supervisor {
	t.Helper()
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		if f != nil {
			o.Forge = f
		}
	})
	_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		c.Folders[0].InPlace = false
		return nil
	})
	require.NoError(t, err)
	gittest.Run(t, h.repo, "config", "user.name", "Person")
	gittest.Run(t, h.repo, "config", "user.email", "person@example.com")
	return s
}

func deliverCmd(h *harness, dlv, run, task, action, target string) hostapi.DeliverCommand {
	return hostapi.DeliverCommand{Delivery: dlv, Run: run, Task: task, Folder: h.fld, Action: action, Commit: true,
		Source: "master", Target: target, Message: "Add the notes"}
}

func send(t *testing.T, h *harness, s *Supervisor, c hostapi.DeliverCommand) fakedesklet.DeliveryView {
	t.Helper()
	h.srv.SendDeliver(c.Delivery, c.Run, c)
	h.dispatch(t, s)
	s.runs.Wait()
	return h.srv.Delivery(c.Delivery)
}

func stepStates(v fakedesklet.DeliveryView) []string {
	out := make([]string, 0, len(v.Steps))
	for _, p := range v.Steps {
		out = append(out, p.Step+":"+p.State)
	}
	return out
}

func assertNoDelivery(t *testing.T, h *harness, dlv string) {
	t.Helper()
	_, ok, err := h.dir.LoadDelivery(dlv)
	require.NoError(t, err)
	assert.False(t, ok, "the record is dropped")
}

func bareRemote(t *testing.T, repo string) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	require.NoError(t, os.MkdirAll(remote, 0o750))
	gittest.Run(t, remote, "init", "-q", "--bare")
	gittest.Run(t, repo, "remote", "add", "origin", remote)
	gittest.Run(t, repo, "push", "-q", "-u", "origin", "master")
	return remote
}

func TestSupervisor_Deliver(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		action    string
		target    string
		newBranch bool
		remote    bool
		steps     []string
	}{
		{name: "merge into the checked-out branch", action: hostapi.ActionMerge, target: "master",
			steps: []string{"commit:done", "merge:done"}},
		{name: "merge and push", action: hostapi.ActionMergePush, target: "master", remote: true,
			steps: []string{"commit:done", "merge:done", "push:done"}},
		{name: "a pull request from a new branch", action: hostapi.ActionPR, target: "fix-notes", newBranch: true,
			remote: true, steps: []string{"commit:done", "merge:done", "push:done", "pr:done"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			f := &prForge{fakeForge: fakeForge{state: forge.StateReady}}
			s := deliverySupervisor(t, h, f)
			head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
			var remote string
			if tc.remote {
				remote = bareRemote(t, h.repo)
			}
			gittest.Write(t, h.repo, map[string]string{"README.md": "mine, uncommitted\n"})
			run, task := changedRun(t, h, s)

			dlv := h.srv.NewDelivery(run, tc.action)
			c := deliverCmd(h, dlv, run, task, tc.action, tc.target)
			c.NewBranch = tc.newBranch
			c.Source = "someone-elses-branch"
			if tc.action == hostapi.ActionPR {
				c.PR = &hostapi.DeliverPR{Title: "Notes", Body: "Adds notes.", Base: "master"}
				require.NoError(t, h.dir.SavePR(hoststate.PullRequest{Delivery: "dlv_aaaaaaaaaaaa", Folder: h.repo,
					Number: 7, Seen: []string{"review-1"}, Reported: "reported"}))
			}
			v := send(t, h, s, c)

			require.Equal(t, tc.steps, stepStates(v), "%+v", v.Steps)
			assert.Equal(t, fakedesklet.DeliveryEnded, v.State)
			commit := v.Steps[0].CommitSHA
			assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", commit+"^"), "the parent is the copy's base")
			assert.Equal(t, "hello\n", gittest.Run(t, h.repo, "show", commit+":README.md")+"\n",
				"the person's uncommitted edit never reaches the commit")
			assert.Equal(t, "from the agent", gittest.Run(t, h.repo, "show", commit+":notes.txt"))
			assert.Equal(t, commit, gittest.Run(t, h.repo, "rev-parse", tc.target), "the payload's source is ignored")
			assert.Equal(t, commit, v.Steps[1].MergeSHA)
			if tc.target == "master" {
				assert.Equal(t, "from the agent", read(t, h.repo, "notes.txt"), "the checkout follows its branch")
				assert.Equal(t, "mine, uncommitted\n", read(t, h.repo, "README.md"))
			}
			if tc.remote {
				assert.Equal(t, commit, gittest.Run(t, remote, "rev-parse", tc.target))
			}
			if tc.action == hostapi.ActionPR {
				assert.Equal(t, []forge.Spec{{Head: "fix-notes", Base: "master", Title: "Notes", Body: "Adds notes."}},
					f.opened)
				assert.Equal(t, 7, v.Steps[3].PRNumber)

				prs, err := h.dir.PRs()
				require.NoError(t, err)
				require.Len(t, prs, 1, "the pull request it opened is watched")
				assert.Equal(t, hoststate.PullRequest{Delivery: dlv, Folder: h.repo, Remote: remote,
					Number: 7, OpenedAt: prs[0].OpenedAt, Seen: []string{"review-1"},
					Reported: "reported"}, prs[0], "an earlier delivery's comments are never sent again")
			}
			assertCopyGone(t, h, task)
			assert.Equal(t, commit, gittest.Run(t, h.repo, "rev-parse", tc.target), "the target branch stays")
			assertNoDelivery(t, h, dlv)
		})
	}
}

func TestSupervisor_DeliverMergeMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		commit  bool
		message string
		want    string
	}{
		{name: "a task is named by its commit, never by its hidden branch", commit: true, message: "Add the notes",
			want: `Merge "Add the notes" into release`},
		{name: "a merge of branches takes the person's message", message: "Bring feature into release\n\nFor 2.0.",
			want: "Bring feature into release\n\nFor 2.0."},
		{name: "a merge of branches without a message names its branches",
			want: "Merge branch 'feature' into release"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := deliverySupervisor(t, h, nil)
			run, task := changedRun(t, h, s)
			gittest.Run(t, h.repo, "checkout", "-q", "-b", "feature")
			gittest.Write(t, h.repo, map[string]string{"feature.txt": "feature\n"})
			feature := gittest.Commit(t, h.repo, "feature work")
			gittest.Run(t, h.repo, "checkout", "-q", "-b", "release", "master")
			gittest.Write(t, h.repo, map[string]string{"other.txt": "release\n"})
			gittest.Commit(t, h.repo, "release work")
			gittest.Run(t, h.repo, "checkout", "-q", "master")

			dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
			c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "release")
			c.Message = tc.message
			if !tc.commit {
				c.Commit, c.Source, c.SourceSHA = false, "feature", feature
			}
			v := send(t, h, s, c)

			last := v.Steps[len(v.Steps)-1]
			require.Equal(t, "merge:done", last.Step+":"+last.State, "%+v", v.Steps)
			assert.Equal(t, tc.want, gittest.Run(t, h.repo, "log", "-1", "--format=%B", last.MergeSHA))
		})
	}
}

func TestSupervisor_DeliverAddsOnlyItsObjects(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	gittest.Run(t, h.repo, "checkout", "-q", "-b", "release")
	gittest.Write(t, h.repo, map[string]string{"other.txt": "release\n"})
	gittest.Commit(t, h.repo, "release work")
	gittest.Run(t, h.repo, "checkout", "-q", "master")
	gittest.Write(t, h.repo, map[string]string{"README.md": "mine, uncommitted\n", "draft.txt": "untracked\n"})
	mine := []string{gittest.Run(t, h.repo, "hash-object", "README.md"), gittest.Run(t, h.repo, "hash-object", "draft.txt")}
	before := gittest.Objects(t, h.repo)
	run, task := changedRun(t, h, s)

	dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
	v := send(t, h, s, deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "release"))
	require.Equal(t, []string{"commit:done", "merge:done"}, stepStates(v), "%+v", v.Steps)
	commit, merge := v.Steps[0].CommitSHA, v.Steps[1].MergeSHA
	require.NotEqual(t, commit, merge, "the target moved on, so the merge is its own commit")

	reached := map[string]bool{}
	for _, id := range strings.Fields(gittest.Run(t, h.repo, "rev-list", "--objects", "--no-object-names", merge)) {
		reached[id] = true
	}
	var added []string
	for _, o := range gittest.Objects(t, h.repo) {
		if !slices.Contains(before, o) {
			id, _, _ := strings.Cut(o, "_")
			assert.True(t, reached[id], "%s is not reached by the delivery", o)
			added = append(added, o)
		}
	}
	assert.Contains(t, added, commit+"_commit")
	assert.Contains(t, added, merge+"_commit")
	assert.Equal(t, 2, len(slices.DeleteFunc(slices.Clone(added), func(o string) bool {
		return !strings.HasSuffix(o, "_commit")
	})), "no commit but the delivery's and its merge: %v", added)
	for _, id := range mine {
		assert.NotContains(t, added, id+"_blob", "the person's uncommitted files stay out of the repository")
	}
}

func TestSupervisor_DeliverFailures(t *testing.T) {
	t.Parallel()

	t.Run("a failed step drops the record and a retry resumes after the done step", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)
		gittest.Write(t, h.repo, map[string]string{"notes.txt": "mine\n"})

		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master")
		v := send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:failed"}, stepStates(v))
		assert.Equal(t, fmt.Sprintf(textTouched, "master", "repo", "notes.txt"), v.Steps[1].Error)
		assert.Equal(t, []string{"notes.txt"}, v.Steps[1].Files)
		assertNoDelivery(t, h, dlv)
		assert.Equal(t, "mine\n", read(t, h.repo, "notes.txt"))

		require.NoError(t, os.Remove(filepath.Join(h.repo, "notes.txt")))
		commit := v.Steps[0].CommitSHA
		c.Done.Commit = &commit
		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:failed", "merge:done"}, stepStates(v),
			"the commit is not made again")
		assert.Equal(t, commit, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertCopyGone(t, h, task)
	})

	t.Run("a step Desklet refuses is posted as failed, so the delivery does not stay working", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)
		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		h.srv.RefuseStep(dlv, "done")

		v := send(t, h, s, deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master"))
		require.Equal(t, []string{"commit:failed"}, stepStates(v))
		assert.Equal(t, textStepRefused, v.Steps[0].Error)
		assert.Equal(t, fakedesklet.DeliveryFailed, v.State)
		assertNoDelivery(t, h, dlv)
	})

	t.Run("a target without the copy's base refuses the merge in plain words", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		gittest.Run(t, h.repo, "branch", "release")
		gittest.Commit(t, h.repo, "later")
		release := gittest.Run(t, h.repo, "rev-parse", "release")
		run, task := changedRun(t, h, s)

		v := send(t, h, s, deliverCmd(h, h.srv.NewDelivery(run, hostapi.ActionMerge), run, task, hostapi.ActionMerge, "release"))
		require.Equal(t, []string{"commit:done", "merge:failed"}, stepStates(v))
		assert.Equal(t, "release does not have the commit these changes start from, so the merge would also bring "+
			"1 other commit. Pick master or a branch made from it.", v.Steps[1].Error)
		assert.Equal(t, release, gittest.Run(t, h.repo, "rev-parse", "release"))
	})

	t.Run("a record a newer command saved is not closed by the older settle, nor its merge", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		d := hoststate.Delivery{ID: "dlv_1", Task: "tsk_1", Rev: 2}
		require.NoError(t, h.dir.SaveDelivery(d))
		sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		require.NoError(t, h.dir.SaveDeliveryMerge(d.ID, sha))

		s.closeDelivery(hoststate.Delivery{ID: d.ID, Rev: 1}, s.log)
		_, ok, err := h.dir.LoadDelivery(d.ID)
		require.NoError(t, err)
		assert.True(t, ok)
		made, err := h.dir.LoadDeliveryMerge(d.ID)
		require.NoError(t, err)
		assert.Equal(t, sha, made, "the kept delivery still pushes its own merge")

		s.closeDelivery(d, s.log)
		assertNoDelivery(t, h, d.ID)
		made, _ = h.dir.LoadDeliveryMerge(d.ID)
		assert.Empty(t, made)
	})

	t.Run("an action above the folder's limit fails its step and changes nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)
		_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
			c.Folders[0].Deliver = hoststate.DeliverMerge
			return nil
		})
		require.NoError(t, err)

		dlv := h.srv.NewDelivery(run, hostapi.ActionPR)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionPR, "fix-notes")
		c.NewBranch = true
		c.PR = &hostapi.DeliverPR{Title: "Notes", Base: "master"}
		v := send(t, h, s, c)
		require.Equal(t, []string{"commit:failed"}, stepStates(v))
		assert.Equal(t, "This computer does not let Desklet open pull requests from repo. "+
			"To allow it, run `desklet host folder deliver repo pr` on it.", v.Steps[0].Error)
		assert.Equal(t, fakedesklet.DeliveryFailed, v.State)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertNoDelivery(t, h, dlv)
	})

	t.Run("a folder removed from the config fails the delivery and changes nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)
		_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
			c.Folders = nil
			return nil
		})
		require.NoError(t, err)

		dlv := h.srv.NewDelivery(run, hostapi.ActionPR)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionPR, "fix-notes")
		c.NewBranch = true
		c.PR = &hostapi.DeliverPR{Title: "Notes", Base: "master"}
		v := send(t, h, s, c)
		require.Equal(t, []string{"commit:failed"}, stepStates(v))
		assert.Equal(t, fmt.Sprintf(textNoFolder, s.hostName()), v.Steps[0].Error)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
		assert.Empty(t, gittest.Run(t, h.repo, "branch", "--list", "fix-notes"))
	})

	t.Run("a busy task fails the current step and changes nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)
		s.mu.Lock()
		s.asking[task] = 1
		s.mu.Unlock()

		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		v := send(t, h, s, deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master"))
		require.Equal(t, []string{"commit:failed"}, stepStates(v))
		assert.Equal(t, textStillWorking, v.Steps[0].Error)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
		assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", task))
	})

	t.Run("a merge-only delivery refuses a source that moved", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)
		gittest.Run(t, h.repo, "branch", "feature")
		proposed := gittest.Run(t, h.repo, "rev-parse", "feature")
		gittest.Run(t, h.repo, "update-ref", "refs/heads/feature", gittest.Commit(t, h.repo, "later"))

		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "release")
		c.Commit, c.Source, c.SourceSHA = false, "feature", proposed
		gittest.Run(t, h.repo, "branch", "release", proposed)
		v := send(t, h, s, c)
		require.Equal(t, []string{"merge:failed"}, stepStates(v))
		assert.Equal(t, fmt.Sprintf(textSourceMoved, "feature"), v.Steps[0].Error)
		assert.Equal(t, proposed, gittest.Run(t, h.repo, "rev-parse", "release"))
	})

	t.Run("a push without a remote fails, and leaving keeps the merge and removes the copy", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)

		dlv := h.srv.NewDelivery(run, hostapi.ActionMergePush)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionMergePush, "master")
		v := send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:done", "push:failed"}, stepStates(v))
		assert.Equal(t, fmt.Sprintf(textNoRemote, "master"), v.Steps[2].Error)
		assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", task))

		c.End = hostapi.EndLeft
		send(t, h, s, c)
		assertCopyGone(t, h, task)
		assert.Equal(t, v.Steps[1].MergeSHA, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertNoDelivery(t, h, dlv)
	})

	t.Run("a retry refuses saved results git no longer holds", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)

		gittest.Run(t, h.repo, "checkout", "-q", "-b", "other")
		other := gittest.Commit(t, h.repo, "not the agent's")
		gittest.Run(t, h.repo, "checkout", "-q", "master")

		dlv := h.srv.NewDelivery(run, hostapi.ActionMergePush)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionMergePush, "master")
		c.Done.Commit = &other
		v := send(t, h, s, c)
		require.Equal(t, []string{"merge:failed"}, stepStates(v))
		assert.Equal(t, textCommitUnknown, v.Steps[0].Error)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))

		c.Done.Commit = nil
		v = send(t, h, s, c)
		require.Equal(t, []string{"merge:failed", "commit:done", "merge:done", "push:failed"}, stepStates(v))
		commit, merge := v.Steps[1].CommitSHA, v.Steps[2].MergeSHA
		gittest.Run(t, h.repo, "update-ref", "refs/heads/master", head)
		bareRemote(t, h.repo)
		gittest.Run(t, h.repo, "update-ref", "refs/heads/master", merge)

		c.Done.Commit, c.Done.Merge = &commit, &head
		v = send(t, h, s, c)
		assert.Equal(t, textMergeUnknown, v.Steps[len(v.Steps)-1].Error)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "origin/master"), "the target's older commit is not pushed")

		gittest.Run(t, h.repo, "update-ref", "refs/heads/master", head)
		c.Done.Merge = &merge
		v = send(t, h, s, c)
		assert.Equal(t, fmt.Sprintf(textMergeGone, "master"), v.Steps[len(v.Steps)-1].Error)
		assert.Equal(t, hostapi.StepFailed, v.Steps[len(v.Steps)-1].State)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "origin/master"), "the stale merge is not pushed")

		next := h.srv.NewDelivery(run, hostapi.ActionMergePush)
		c = deliverCmd(h, next, run, task, hostapi.ActionMergePush, "master")
		c.Done.Commit = &commit
		v = send(t, h, s, c)
		assert.Equal(t, textCommitUnknown, v.Steps[0].Error, "another delivery never takes this one's commit")
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
	})

	t.Run("canceling keeps the copy", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)
		gittest.Run(t, h.repo, "config", "--unset", "user.name")

		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master")
		v := send(t, h, s, c)
		require.Equal(t, []string{"commit:failed"}, stepStates(v))
		assert.Equal(t, fmt.Sprintf(textNoIdentity, "repo"), v.Steps[0].Error)

		c.End = hostapi.EndCanceled
		send(t, h, s, c)
		assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", task))
		assertNoDelivery(t, h, dlv)
	})

	t.Run("an ended delivery drops the record without moving on", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)
		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		h.srv.EndDelivery(dlv)

		v := send(t, h, s, deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master"))
		assert.Empty(t, v.Steps)
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertNoDelivery(t, h, dlv)
	})
}

func TestSupervisor_reconcileDeliveries(t *testing.T) {
	t.Parallel()

	t.Run("a restart resumes after the saved step", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run, task := changedRun(t, h, s)
		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		d := s.newDelivery(deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master"))
		commit, err := s.commitStep(context.Background(), &d)
		require.NoError(t, err)
		d.SetResult(hoststate.DeliveryStep{Step: hostapi.StepCommit, State: hostapi.StepDone, CommitSHA: commit, Posted: true})
		require.NoError(t, h.dir.SaveDelivery(d))

		again := newSupervisor(t, h, nil)
		require.NoError(t, again.Reconcile(context.Background()))
		again.runs.Wait()

		v := h.srv.Delivery(dlv)
		require.Equal(t, []string{"merge:done"}, stepStates(v))
		assert.Equal(t, commit, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertCopyGone(t, h, task)
		assertNoDelivery(t, h, dlv)
	})

	t.Run("a restart posts a saved failure and does not run the step again", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)
		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		d := s.newDelivery(deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "master"))
		d.SetResult(hoststate.DeliveryStep{Step: hostapi.StepCommit, State: hostapi.StepFailed, Error: "no"})
		require.NoError(t, h.dir.SaveDelivery(d))

		again := newSupervisor(t, h, nil)
		require.NoError(t, again.Reconcile(context.Background()))
		again.runs.Wait()

		assert.Equal(t, []string{"commit:failed"}, stepStates(h.srv.Delivery(dlv)))
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "master"))
		assertNoDelivery(t, h, dlv)
	})
}

func TestSupervisor_DeleteBranch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		prepare func(t *testing.T, h *harness) (sha string)
		state   string
		error   string
	}{
		{name: "a merged branch is deleted", state: hostapi.SourceDeleted},
		{name: "a moved branch is kept", state: hostapi.SourceDeleteFailed,
			error: fmt.Sprintf(textDeleteMoved, "feature"),
			prepare: func(t *testing.T, h *harness) string {
				sha := gittest.Run(t, h.repo, "rev-parse", "feature")
				gittest.Run(t, h.repo, "checkout", "-q", "feature")
				gittest.Commit(t, h.repo, "more")
				gittest.Run(t, h.repo, "checkout", "-q", "master")
				return sha
			}},
		{name: "a branch no longer merged is kept", state: hostapi.SourceDeleteFailed,
			error: fmt.Sprintf(textDeleteNotMerged, "feature", "master"),
			prepare: func(t *testing.T, h *harness) string {
				sha := gittest.Run(t, h.repo, "rev-parse", "feature")
				gittest.Run(t, h.repo, "reset", "-q", "--hard", "HEAD~1")
				return sha
			}},
		{name: "a checked-out branch is kept", state: hostapi.SourceDeleteFailed,
			error: fmt.Sprintf(textDeleteOpen, "feature", "repo"),
			prepare: func(t *testing.T, h *harness) string {
				gittest.Run(t, h.repo, "checkout", "-q", "feature")
				return gittest.Run(t, h.repo, "rev-parse", "feature")
			}},
		{name: "a folder that allows no delivery keeps its branches", state: hostapi.SourceDeleteFailed,
			error: "This computer does not let Desklet merge from repo. " +
				"To allow it, run `desklet host folder deliver repo merge` on it.",
			prepare: func(t *testing.T, h *harness) string {
				_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
					c.Folders[0].Deliver = hoststate.DeliverNone
					return nil
				})
				require.NoError(t, err)
				return gittest.Run(t, h.repo, "rev-parse", "feature")
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := deliverySupervisor(t, h, nil)
			run := h.srv.StartRun(startRun("#fake say done"))
			gittest.Run(t, h.repo, "checkout", "-q", "-b", "feature")
			gittest.Commit(t, h.repo, "feature work")
			gittest.Run(t, h.repo, "checkout", "-q", "master")
			gittest.Run(t, h.repo, "merge", "-q", "--ff-only", "feature")
			sha := gittest.Run(t, h.repo, "rev-parse", "feature")
			if tc.prepare != nil {
				sha = tc.prepare(t, h)
			}

			dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
			c := hostapi.DeleteBranchCommand{Delivery: dlv, Attempt: 1, Folder: h.fld, Branch: "feature", Sha: sha,
				Target: "master"}
			h.srv.SendDeleteBranch(dlv, c)
			h.dispatch(t, s)
			s.runs.Wait()

			got := h.srv.Delivery(dlv).SourceDeletes
			require.Len(t, got, 1)
			assert.Equal(t, fakedesklet.SourceDeletePost{Attempt: 1, State: tc.state, Error: tc.error}, got[0])
			listed := gittest.Run(t, h.repo, "branch", "--list", "feature")
			assert.Equal(t, tc.state == hostapi.SourceDeleteFailed, listed != "", "a refused deletion keeps the branch")
			list, err := h.dir.BranchDeletes()
			require.NoError(t, err)
			assert.Empty(t, list)
		})
	}

	t.Run("a deletion saved before a restart runs at start, and a repeat answers again", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := deliverySupervisor(t, h, nil)
		run := h.srv.StartRun(startRun("#fake say done"))
		gittest.Run(t, h.repo, "branch", "feature")
		sha := gittest.Run(t, h.repo, "rev-parse", "feature")
		dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
		require.NoError(t, h.dir.SaveBranchDelete(hoststate.BranchDelete{Delivery: dlv, Attempt: 2, Folder: h.repo,
			Label: "repo", Branch: "feature", Sha: sha, Target: "master"}))

		require.NoError(t, s.Reconcile(context.Background()))
		s.runs.Wait()
		assert.Empty(t, gittest.Run(t, h.repo, "branch", "--list", "feature"))

		h.srv.SendDeleteBranch(dlv, hostapi.DeleteBranchCommand{Delivery: dlv, Attempt: 2, Folder: h.fld,
			Branch: "feature", Sha: sha, Target: "master"})
		h.dispatch(t, s)
		s.runs.Wait()
		want := fakedesklet.SourceDeletePost{Attempt: 2, State: hostapi.SourceDeleted}
		assert.Equal(t, []fakedesklet.SourceDeletePost{want, want}, h.srv.Delivery(dlv).SourceDeletes)
	})
}

func TestHostRefs_foreign(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	bareRemote(t, h.repo)
	gittest.Run(t, h.repo, "branch", "release")
	gittest.Run(t, h.repo, "branch", "old")
	gitDir := filepath.Join(h.repo, ".git")
	since := s.run.Refs.now()
	before, err := sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)

	run, task := changedRun(t, h, s)
	dlv := h.srv.NewDelivery(run, hostapi.ActionMergePush)
	v := send(t, h, s, deliverCmd(h, dlv, run, task, hostapi.ActionMergePush, "release"))
	require.Equal(t, []string{"commit:done", "merge:done", "push:done"}, stepStates(v))

	second := startRun("#fake write more.txt more\n#fake say done")
	second.Task.ID = "tsk_second"
	run2 := h.supervisedRun(t, s, second)
	dlv2 := h.srv.NewDelivery(run2, hostapi.ActionMerge)
	c := deliverCmd(h, dlv2, run2, second.Task.ID, hostapi.ActionMerge, "fresh")
	c.NewBranch = true
	require.Equal(t, []string{"commit:done", "merge:done"}, stepStates(send(t, h, s, c)))

	old := gittest.Run(t, h.repo, "rev-parse", "old")
	h.srv.SendDeleteBranch(dlv, hostapi.DeleteBranchCommand{Delivery: dlv, Attempt: 1, Folder: h.fld, Branch: "old",
		Sha: old, Target: "master"})
	h.dispatch(t, s)
	s.runs.Wait()
	require.Equal(t, hostapi.SourceDeleted, h.srv.Delivery(dlv).SourceDeletes[0].State)

	after, err := sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	changed := sandbox.ChangedRefs(before, after, map[string]bool{sandbox.HeadRef: true})
	require.Subset(t, changed, []string{"refs/heads/release", "refs/heads/fresh", "refs/heads/old",
		"refs/remotes/origin/release"})
	foreign := s.run.Refs.foreign(gitDir, since, changed, after)
	for _, ref := range foreign {
		assert.Contains(t, ref, "refs/heads/desklet/", "only the copies' own branches are left for the run's check")
	}

	gittest.Run(t, h.repo, "update-ref", "refs/heads/release", gittest.Run(t, h.repo, "rev-parse", "fresh"))
	after, err = sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	assert.Contains(t, s.run.Refs.foreign(gitDir, since, sandbox.ChangedRefs(before, after, nil), after),
		"refs/heads/release", "an agent's own write to a ref the host wrote is still reported")

	gittest.Run(t, h.repo, "branch", "old", old)
	since = s.run.Refs.now()
	before, err = sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	gittest.Run(t, h.repo, "branch", "-D", "old")
	after, err = sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	assert.Equal(t, []string{"refs/heads/old"}, s.run.Refs.foreign(gitDir, since, sandbox.ChangedRefs(before, after, nil), after),
		"a host write finished before the run's snapshot does not excuse a later one")

	gittest.Run(t, h.repo, "branch", "old", old)
	gittest.Run(t, h.repo, "config", "branch.old.remote", "origin")
	since = s.run.Refs.now()
	before, err = sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "config.lock"), nil, 0o600))
	h.srv.SendDeleteBranch(dlv, hostapi.DeleteBranchCommand{Delivery: dlv, Attempt: 2, Folder: h.fld, Branch: "old",
		Sha: old, Target: "master"})
	h.dispatch(t, s)
	s.runs.Wait()
	require.NoError(t, os.Remove(filepath.Join(gitDir, "config.lock")))
	require.Equal(t, hostapi.SourceDeleteFailed, h.srv.Delivery(dlv).SourceDeletes[1].State)
	after, err = sandbox.SnapshotRefs(context.Background(), gitDir)
	require.NoError(t, err)
	assert.Empty(t, s.run.Refs.foreign(gitDir, since, sandbox.ChangedRefs(before, after, nil), after),
		"a deletion that failed only its cleanup still excuses the deleted branch")

	refs, ref := newHostRefs(), "refs/heads/release"
	since = refs.now()
	refs.wrote(h.repo, ref, "a")(true)
	refs.wrote(h.repo, ref, "b")(false)
	assert.Empty(t, refs.foreign(gitDir, since, []string{ref}, sandbox.Refs{ref: "a"}),
		"a failed write keeps the exemption of an earlier one")

	early, late := refs.wrote(h.repo, ref, "c"), refs.wrote(h.repo, ref, "d")
	late(true)
	early(true)
	assert.Empty(t, refs.foreign(gitDir, since, []string{ref}, sandbox.Refs{ref: "d"}),
		"an earlier write finishing late keeps the exemption of a later one")
}

func conflictDelivery(t *testing.T) (*harness, *Supervisor, hostapi.DeliverCommand, fakedesklet.DeliveryView) {
	t.Helper()
	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	gittest.Run(t, h.repo, "checkout", "-q", "-b", "release")
	gittest.Write(t, h.repo, map[string]string{"crlf.txt": "a\r\nb\r\n", "bom.txt": "\xef\xbb\xbftarget\n",
		"release.txt": "release\n"})
	gittest.Commit(t, h.repo, "release work")
	gittest.Run(t, h.repo, "checkout", "-q", "master")

	st := startRun("#fake write crlf.txt agent\n#fake write bom.txt agent\n#fake say done")
	st.Task.ID = "tsk_conflict"
	run := h.supervisedRun(t, s, st)
	dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
	c := deliverCmd(h, dlv, run, st.Task.ID, hostapi.ActionMerge, "release")
	v := send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict"}, stepStates(v), "%+v", v.Steps)
	commit := v.Steps[0].CommitSHA
	c.Done.Commit = &commit
	c.Resolution = &hostapi.Resolution{Set: v.Steps[1].Set}
	return h, s, c, v
}

func fileN(t *testing.T, m fakedesklet.MergeSetView, path string) int {
	t.Helper()
	for _, f := range m.Files {
		if f.Path == path {
			return f.N
		}
	}
	t.Fatalf("%s is not in the set", path)
	return 0
}

func TestSupervisor_DeliverConflicts(t *testing.T) {
	t.Parallel()

	t.Run("a conflict uploads the set and changes no branch; a resolution by hand merges it", func(t *testing.T) {
		t.Parallel()

		h, s, c, v := conflictDelivery(t)
		release := gittest.Run(t, h.repo, "rev-parse", "release")
		set := v.Steps[1].Set

		m := h.srv.MergeSet(set)
		assert.True(t, m.Complete, "the set is complete before the step is posted")
		assert.Equal(t, c.Delivery, m.Owner)
		assert.Equal(t, release, m.TargetSHA)
		assert.Equal(t, v.Steps[0].CommitSHA, m.SourceSHA)
		crlf, bom := fileN(t, m, "crlf.txt"), fileN(t, m, "bom.txt")
		assert.Equal(t, "crlf", m.Files[crlf-1].EOL)
		assert.True(t, m.Files[bom-1].BOM)
		assert.Equal(t, "a\r\nb\r\n", string(m.Blobs[fmt.Sprintf("%d/target", crlf)]))
		assert.Equal(t, "agent", string(m.Blobs[fmt.Sprintf("%d/source", crlf)]))
		assert.NotContains(t, m.Blobs, fmt.Sprintf("%d/base", crlf), "an added file has no base")
		saved, ok, err := h.dir.LoadDelivery(c.Delivery)
		require.NoError(t, err)
		require.True(t, ok, "the record waits for the resolution")
		assert.Equal(t, &hoststate.DeliveryConflict{Set: set, Target: release, Source: m.SourceSHA}, saved.Conflict)

		h.srv.ResolveMerge(set, []fakedesklet.MergeTake{{N: crlf, Take: "result"}, {N: bom, Take: "result"}},
			map[int][]byte{crlf: []byte("x\ny\n"), bom: []byte("merged\n")})
		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:conflict", "merge:done"}, stepStates(v), "%+v", v.Steps)

		merged := gittest.Run(t, h.repo, "rev-parse", "release")
		assert.Equal(t, v.Steps[2].MergeSHA, merged)
		assert.Equal(t, release+"\n"+m.SourceSHA, gittest.Run(t, h.repo, "rev-parse", merged+"^1", merged+"^2"),
			"the parents are the target and the task commit")
		assert.Equal(t, "x\r\ny", gittest.Run(t, h.repo, "show", merged+":crlf.txt"), "the line endings are kept")
		assert.Equal(t, "\xef\xbb\xbfmerged", gittest.Run(t, h.repo, "show", merged+":bom.txt"), "the BOM is kept")
		assertCopyGone(t, h, c.Task)
		assertNoDelivery(t, h, c.Delivery)
	})

	t.Run("a target that moved after the conflict posts stale", func(t *testing.T) {
		t.Parallel()

		h, s, c, v := conflictDelivery(t)
		set := v.Steps[1].Set
		m := h.srv.MergeSet(set)
		h.srv.ResolveMerge(set, []fakedesklet.MergeTake{{N: 1, Take: "source"}, {N: 2, Take: "source"}}, nil)
		gittest.Run(t, h.repo, "checkout", "-q", "release")
		moved := gittest.Commit(t, h.repo, "more release work")
		gittest.Run(t, h.repo, "checkout", "-q", "master")
		require.NotEqual(t, m.TargetSHA, moved)

		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:conflict", "merge:failed"}, stepStates(v))
		assert.Equal(t, stepErrorStale, v.Steps[2].Error)
		assert.Equal(t, moved, gittest.Run(t, h.repo, "rev-parse", "release"))
		assertNoDelivery(t, h, c.Delivery)
	})

	t.Run("a resolution that failed on the person's edits merges on a retry", func(t *testing.T) {
		t.Parallel()

		h, s, c, v := conflictDelivery(t)
		set := v.Steps[1].Set
		h.srv.ResolveMerge(set, []fakedesklet.MergeTake{{N: 1, Take: "source"}, {N: 2, Take: "source"}}, nil)
		gittest.Run(t, h.repo, "checkout", "-q", "release")
		gittest.Write(t, h.repo, map[string]string{"crlf.txt": "mine\n"})

		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:conflict", "merge:failed"}, stepStates(v))
		assert.Contains(t, v.Steps[2].Error, "crlf.txt")

		gittest.Run(t, h.repo, "checkout", "--", "crlf.txt")
		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:conflict", "merge:failed", "merge:done"}, stepStates(v),
			"the set the person resolved is still the one to apply")
		assert.Equal(t, "agent", gittest.Run(t, h.repo, "show", "release:crlf.txt"))
	})

	t.Run("a resolution naming a file outside the set changes nothing", func(t *testing.T) {
		t.Parallel()

		h, s, c, v := conflictDelivery(t)
		release := gittest.Run(t, h.repo, "rev-parse", "release")
		h.srv.ResolveMerge(v.Steps[1].Set, []fakedesklet.MergeTake{{N: 1, Take: "source"}, {N: 3, Take: "source"}}, nil)

		v = send(t, h, s, c)
		require.Equal(t, []string{"commit:done", "merge:conflict", "merge:failed"}, stepStates(v))
		assert.Equal(t, release, gittest.Run(t, h.repo, "rev-parse", "release"))
		assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", c.Task))
	})
}
