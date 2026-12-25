package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestSupervisor_ResolveByAgent(t *testing.T) {
	t.Parallel()

	h, s, c, v := conflictDelivery(t)
	set := v.Steps[1].Set
	m := h.srv.MergeSet(set)
	before, _, err := h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	objects, refs := gittest.Objects(t, h.repo), gittest.Run(t, h.repo, "for-each-ref")

	st := startRun("#fake read crlf.txt\n#fake write crlf.txt resolved\n#fake write bom.txt resolved\n#fake say done")
	st.Task.ID = c.Task
	st.Merge = &fakedesklet.StartMerge{Delivery: c.Delivery, Set: set, Target: "release", TargetSHA: m.TargetSHA,
		SourceSHA: m.SourceSHA}
	run := h.supervisedRun(t, s, st)
	assert.Equal(t, objects, gittest.Objects(t, h.repo), "the resolution run adds no object to the repository")
	assert.Equal(t, refs, gittest.Run(t, h.repo, "for-each-ref"), "the resolution run moves no ref")

	rv := h.srv.Run(run)
	assert.Contains(t, eventTexts(t, rv, "message"), "<<<<<<<", "the agent starts from the conflict markers")
	paths := make([]string, 0, len(rv.Files))
	for _, f := range rv.Files {
		paths = append(paths, f.Path)
	}
	assert.ElementsMatch(t, []string{"crlf.txt", "bom.txt"}, paths, "the change set holds only the resolution")
	w, _, err := h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	assert.Equal(t, before.Base, w.Base, "the task base stays for a later Apply")
	require.NotNil(t, w.Merge)
	assert.Equal(t, run, w.Merge.Run)

	c.Resolution = &hostapi.Resolution{Run: run}
	v = send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict", "merge:done"}, stepStates(v), "%+v", v.Steps)
	merged := gittest.Run(t, h.repo, "rev-parse", "release")
	assert.Equal(t, v.Steps[2].MergeSHA, merged)
	assert.Equal(t, w.Reviewed, gittest.Run(t, h.repo, "rev-parse", merged+"^{tree}"), "the reviewed tree is merged")
	assert.Equal(t, m.TargetSHA+"\n"+m.SourceSHA, gittest.Run(t, h.repo, "rev-parse", merged+"^1", merged+"^2"))
	assert.Equal(t, "release", gittest.Run(t, h.repo, "show", merged+":release.txt"))
	assertCopyGone(t, h, c.Task)
}

func TestSupervisor_ResolveByAgentStale(t *testing.T) {
	t.Parallel()

	h, s, c, v := conflictDelivery(t)
	set := v.Steps[1].Set
	m := h.srv.MergeSet(set)
	st := startRun("#fake write crlf.txt resolved\n#fake write bom.txt resolved\n#fake say done")
	st.Task.ID = c.Task
	st.Merge = &fakedesklet.StartMerge{Delivery: c.Delivery, Set: set, Target: "release", TargetSHA: m.TargetSHA,
		SourceSHA: m.SourceSHA}
	run := h.supervisedRun(t, s, st)

	gittest.Run(t, h.repo, "checkout", "-q", "release")
	moved := gittest.Commit(t, h.repo, "more release work")
	gittest.Run(t, h.repo, "checkout", "-q", "master")

	c.Resolution = &hostapi.Resolution{Run: run}
	v = send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict", "merge:failed"}, stepStates(v))
	assert.Equal(t, stepErrorStale, v.Steps[2].Error)
	assert.Equal(t, moved, gittest.Run(t, h.repo, "rev-parse", "release"))
}

func TestSupervisor_ResolveByAgentNotUsed(t *testing.T) {
	t.Parallel()

	h, s, c, v := conflictDelivery(t)
	set := v.Steps[1].Set
	m := h.srv.MergeSet(set)
	before, _, err := h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	st := startRun("#fake write crlf.txt resolved\n#fake write bom.txt resolved\n#fake say done")
	st.Task.ID = c.Task
	st.Merge = &fakedesklet.StartMerge{Delivery: c.Delivery, Set: set, Target: "release", TargetSHA: m.TargetSHA,
		SourceSHA: m.SourceSHA}
	h.supervisedRun(t, s, st)

	c.Resolution = nil
	v = send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict", "merge:conflict"}, stepStates(v), "%+v", v.Steps)
	w, _, err := h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	assert.Nil(t, w.Merge)
	assert.Equal(t, before.Reviewed, w.Reviewed, "the task's review is back")
	assert.Equal(t, *c.Done.Commit, gittest.Run(t, h.repo, "rev-parse", w.Branch))
	assert.Equal(t, "agent", read(t, w.Path, "crlf.txt"), "the copy holds the task's change, not the attempt")
	assert.NoFileExists(t, filepath.Join(w.Path, "release.txt"), "the target's changes are not the task's")
}

func TestRunner_PrepareMerge(t *testing.T) {
	t.Parallel()

	h, s, c, v := conflictDelivery(t)
	set := v.Steps[1].Set
	m := h.srv.MergeSet(set)

	t.Run("a source other than the copy's commit for the delivery is refused", func(t *testing.T) {
		other := gittest.Run(t, h.repo, "rev-parse", "master")
		cp := existingCopy(t, h, c.Task)

		tests := []struct {
			name     string
			delivery string
			source   string
		}{
			{"a commit this computer did not make", c.Delivery, other},
			{"the commit made for another delivery", "dlv_other", m.SourceSHA},
			{"no delivery", "", m.SourceSHA},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				r := mergeRunner(h, c.Task, hostapi.Merge{Delivery: tt.delivery, Set: set, Target: "release",
					TargetSHA: m.TargetSHA, SourceSHA: tt.source})
				err := r.prepareMerge(t.Context(), cp)
				require.Error(t, err)
				assert.Equal(t, textCommitUnknown, err.Error())

				w, _, err := h.dir.LoadWorktree(c.Task)
				require.NoError(t, err)
				assert.Nil(t, w.Merge)
				assert.Equal(t, "agent", read(t, cp.Path, "crlf.txt"), "the copy is not written")
			})
		}
	})

	st := startRun("#fake write crlf.txt resolved\n#fake say done")
	st.Task.ID = c.Task
	st.Merge = &fakedesklet.StartMerge{Delivery: c.Delivery, Set: set, Target: "release", TargetSHA: m.TargetSHA,
		SourceSHA: m.SourceSHA}
	run := h.supervisedRun(t, s, st)

	cp, ok, err := folders.Existing(t.Context(), h.repo, c.Task)
	require.NoError(t, err)
	require.True(t, ok)
	r := &runner{opts: runOpts{Dir: h.dir, Git: gitops.New(gitops.Opts{})},
		start: hostapi.Start{Run: run, Task: hostapi.Task{ID: c.Task},
			Merge: &hostapi.Merge{Delivery: c.Delivery, Target: "release", TargetSHA: m.TargetSHA, SourceSHA: m.SourceSHA}},
		folder: runFolder{Path: h.repo, Git: true, Copies: true}}

	require.NoError(t, r.prepareMerge(t.Context(), cp))
	assert.Equal(t, "resolved", read(t, cp.Path, "crlf.txt"), "a resumed run keeps the agent's work")

	w, _, err := h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	w.Merge.Ready = false
	require.NoError(t, h.dir.SaveWorktree(c.Task, w))
	require.NoError(t, r.prepareMerge(t.Context(), cp))
	assert.Contains(t, read(t, cp.Path, "crlf.txt"), "<<<<<<<", "a preparation cut short is written again from the store")
	w, _, err = h.dir.LoadWorktree(c.Task)
	require.NoError(t, err)
	assert.True(t, w.Merge.Ready)
}

func TestRunner_PrepareMerge_source(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	run, task := changedRun(t, h, s)
	target := onBranch(t, h.repo, "release", map[string]string{"shared.txt": "release\n"})
	proposed := onBranch(t, h.repo, "feature", map[string]string{"shared.txt": "feature\n"})

	dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
	c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "release")
	c.Commit, c.Source, c.SourceSHA = false, "feature", proposed
	v := send(t, h, s, c)
	require.Equal(t, []string{"merge:conflict"}, stepStates(v), "%+v", v.Steps)
	cp := existingCopy(t, h, task)
	merge := hostapi.Merge{Delivery: dlv, Set: v.Steps[0].Set, Target: "release", TargetSHA: target,
		SourceSHA: target}

	err := mergeRunner(h, task, merge).prepareMerge(t.Context(), cp)
	require.Error(t, err)
	assert.Equal(t, textCommitUnknown, err.Error(), "a source the delivery did not merge is refused")

	merge.SourceSHA = proposed
	require.NoError(t, mergeRunner(h, task, merge).prepareMerge(t.Context(), cp))
	assert.Contains(t, read(t, cp.Path, "shared.txt"), "<<<<<<<")
}

func TestSupervisor_ResolveByAgent_attributes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	target := onBranch(t, h.repo, "release", map[string]string{"notes.txt": "release\n"})

	st := startRun("#fake write notes.txt agent\n#fake write .gitattributes *.txt filter=mark\n#fake say done")
	st.Task.ID = "tsk_attributes"
	run := h.supervisedRun(t, s, st)
	dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
	c := deliverCmd(h, dlv, run, st.Task.ID, hostapi.ActionMerge, "release")
	v := send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict"}, stepStates(v), "%+v", v.Steps)
	commit := v.Steps[0].CommitSHA
	c.Done.Commit = &commit

	marker := gittest.Filters(t, h.repo)
	ran := func() bool {
		_, err := os.Stat(marker)
		_ = os.Remove(marker)
		return err == nil
	}
	st = startRun("#fake write notes.txt resolved\n#fake say done")
	st.Task.ID = c.Task
	st.Merge = &fakedesklet.StartMerge{Delivery: c.Delivery, Set: v.Steps[1].Set, Target: "release", TargetSHA: target,
		SourceSHA: commit}
	resolved := h.supervisedRun(t, s, st)
	assert.False(t, ran(), "the resolution run ran a filter the source's .gitattributes named")

	c.Resolution = &hostapi.Resolution{Run: resolved}
	v = send(t, h, s, c)
	require.Equal(t, []string{"commit:done", "merge:conflict", "merge:done"}, stepStates(v), "%+v", v.Steps)
	assert.False(t, ran(), "merging the resolution ran a filter the source's .gitattributes named")
	assert.Equal(t, "resolved", gittest.Run(t, h.repo, "show", "release:notes.txt"))
}

func TestSupervisor_ResolveByAgent_rules(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := deliverySupervisor(t, h, nil)
	gittest.Write(t, h.repo, map[string]string{
		".gitignore":           ".env.target\n.env.source\n",
		".desklet/copy.toml":   "copy = [\".env.target\"]\n",
		".desklet/review.toml": "[critical]\npaths = [\"shared.txt\"]\n",
	})
	gittest.Commit(t, h.repo, "rules")
	run, task := changedRun(t, h, s)
	gittest.Write(t, h.repo, map[string]string{".env.target": "target\n", ".env.source": "source\n"})

	target := onBranch(t, h.repo, "release", map[string]string{"shared.txt": "release\n"})
	proposed := onBranch(t, h.repo, "feature", map[string]string{"shared.txt": "feature\n",
		".desklet/copy.toml": "copy = [\".env.source\"]\n", ".desklet/review.toml": "[critical]\npaths = []\n"})
	dlv := h.srv.NewDelivery(run, hostapi.ActionMerge)
	c := deliverCmd(h, dlv, run, task, hostapi.ActionMerge, "release")
	c.Commit, c.Source, c.SourceSHA = false, "feature", proposed
	v := send(t, h, s, c)
	require.Equal(t, []string{"merge:conflict"}, stepStates(v), "%+v", v.Steps)

	st := startRun("#fake write shared.txt resolved\n#fake say done")
	st.Task.ID = task
	st.Merge = &fakedesklet.StartMerge{Delivery: dlv, Set: v.Steps[0].Set, Target: "release", TargetSHA: target,
		SourceSHA: proposed}
	resolved := h.supervisedRun(t, s, st)

	rv := h.srv.Run(resolved)
	require.Equal(t, fakedesklet.RunFinished, rv.State, rv.Error)
	assert.Contains(t, signalKinds(rv), "critical_path", "the target's review rules apply, not the source's")
	cp := existingCopy(t, h, task)
	assert.Equal(t, "target\n", read(t, cp.Path, ".env.target"), "the target's copy.toml is read")
	assert.NoFileExists(t, filepath.Join(cp.Path, ".env.source"), "the source's copy.toml is not")
}

func existingCopy(t *testing.T, h *harness, task string) folders.Copy {
	t.Helper()
	cp, ok, err := folders.Existing(t.Context(), h.repo, task)
	require.NoError(t, err)
	require.True(t, ok)
	return cp
}

func mergeRunner(h *harness, task string, m hostapi.Merge) *runner {
	return &runner{opts: runOpts{Dir: h.dir, Git: gitops.New(gitops.Opts{})},
		start:  hostapi.Start{Run: "run_resolve", Task: hostapi.Task{ID: task}, Merge: &m},
		folder: runFolder{Path: h.repo, Git: true, Copies: true}}
}

func onBranch(t *testing.T, repo, branch string, files map[string]string) string {
	t.Helper()
	gittest.Run(t, repo, "checkout", "-q", "-b", branch, "master")
	gittest.Write(t, repo, files)
	sha := gittest.Commit(t, repo, "on "+branch)
	gittest.Run(t, repo, "checkout", "-q", "master")
	return sha
}

func TestRestoreCopy_leftover(t *testing.T) {
	t.Parallel()

	boot := startLeftover(t, t.TempDir(), false).Boot
	if boot == "" {
		t.Skip("no boot id on this platform")
	}
	h := newHarness(t)
	back := changes.Commit{Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tree: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	w := hoststate.Worktree{Folder: h.repo, Path: t.TempDir(), Branch: "desklet/tsk_1", Base: back, LeftoverBoot: boot,
		Merge: &hoststate.CopyMerge{Run: "run_1", Target: "master", Back: back}}
	require.NoError(t, h.dir.SaveWorktree("tsk_1", w))

	err := restoreCopy(t.Context(), nil, h.dir, nil, "tsk_1", "")
	require.Error(t, err)
	assert.Equal(t, folders.TextUnavailable, err.Error())
	got, _, err := h.dir.LoadWorktree("tsk_1")
	require.NoError(t, err)
	assert.NotNil(t, got.Merge, "a copy with a leftover process is never written")
}

func TestRunner_copyFailures(t *testing.T) {
	t.Parallel()

	const task = "tsk_local"
	unreadable := func(t *testing.T, h *harness) {
		require.NoError(t, os.WriteFile(filepath.Join(h.dir.Root(), "worktrees", task+".json"), []byte("{"), 0o600))
	}
	noBaseStore := func(t *testing.T, h *harness) {
		back := changes.Commit{Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tree: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
		require.NoError(t, h.dir.SaveWorktree(task, hoststate.Worktree{Folder: h.repo, Path: t.TempDir(),
			Branch: "desklet/" + task, Base: back, Merge: &hoststate.CopyMerge{Run: "run_1", Target: "master", Back: back}}))
		require.NoError(t, os.WriteFile(filepath.Join(h.dir.Root(), "bases", task), nil, 0o600))
	}
	prepare := func(t *testing.T, h *harness) error {
		return mergeRunner(h, task, hostapi.Merge{Target: "release"}).prepareMerge(t.Context(), folders.Copy{Path: t.TempDir()})
	}
	restore := func(t *testing.T, h *harness) error {
		return restoreCopy(t.Context(), nil, h.dir, nil, task, "")
	}

	tests := []struct {
		name   string
		broken func(t *testing.T, h *harness)
		call   func(t *testing.T, h *harness) error
		text   string
	}{
		{name: "a resolution run without the copy's record", call: prepare, text: textResolveCopy},
		{name: "a resolution run whose copy record cannot be read", broken: unreadable, call: prepare,
			text: textResolveCopy},
		{name: "a copy record that cannot be read", broken: unreadable, call: restore, text: textRestoreCopy},
		{name: "a base store that cannot be made", broken: noBaseStore, call: restore, text: textRestoreCopy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			if tt.broken != nil {
				tt.broken(t, h)
			}

			err := tt.call(t, h)
			var f *failure
			require.ErrorAs(t, err, &f, "a plain error would leave the run running until the next connection")
			prefix, _, _ := strings.Cut(tt.text, "%s")
			assert.True(t, strings.HasPrefix(f.text, prefix), f.text)
		})
	}
}
