package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const (
	defaultAskTimeout = 30 * time.Minute
	maxAnswer         = 32 << 10

	textNoReopen     = "Could not reopen the agent's session for this question."
	textCopyGone     = "This task's changes are no longer on %s."
	textStillWorking = "The agent is still working on this task."
	textNoAnswer     = "No answer came back."
	textAskTimeout   = "No answer came within 30 minutes."
	noteAskChanged   = "Note from Desklet: the agent changed files while answering: %s. " +
		"These changes are not part of the work you reviewed."
	noteAskStore = "Note from Desklet: %s."
)

func askStart(a hostapi.Ask) hostapi.Start {
	return hostapi.Start{
		Run: a.Run, Attempt: a.About.Attempt,
		Task:   hostapi.Task{ID: a.Task.ID, Title: a.Task.Title, From: a.Question.From},
		Agent:  a.Agent,
		Resume: &hostapi.Resume{Session: a.Resume.Session},
	}
}

func newAskRunner(opts runOpts, a hostapi.Ask, folder runFolder, rt runtimes.Detected, rec hoststate.Run) *runner {
	r := newRunner(opts, askStart(a), folder, rt, rec)
	r.ask = &a
	r.requests.deny, r.requests.ask = true, true
	return r
}

func (r *runner) askRun(ctx context.Context) error {
	if err := r.post(ctx, hostapi.RunStateReq{State: stateRunning}); err != nil {
		return err
	}
	if !r.waitAfter(cancelWait) {
		if r.stopping.Load() {
			return errStopped
		}
		return failf(textStillWorking)
	}
	if r.stopping.Load() {
		return errStopped
	}
	if r.start.Resume.Session == "" {
		return failf(textNoReopen)
	}
	if err := r.prepareDeskFolder(ctx); err != nil {
		return err
	}

	cwd := cmp.Or(r.rec.Worktree, r.folder.Path)
	r.rec.Cwd = cwd
	if w, ok, err := r.opts.Dir.LoadWorktree(r.start.Task.ID); err == nil && ok && r.rec.Worktree != "" {
		if store, err := baseStore(r.opts.Dir, r.start.Task.ID, w); err == nil {
			r.prepareCopy(ctx, cwd, w.Base.Tree, store)
		}
	}
	r.noteBranchTip(ctx, nil)
	r.events.setRoot(cwd)
	store := r.storeBase(ctx, cwd)

	url, err := r.startAgent(ctx, cwd)
	if err != nil {
		return err
	}

	sctx, cancel := context.WithTimeout(r.agentCtx, r.opts.StartTimeout)
	defer cancel()
	if err := r.initialize(sctx); err != nil {
		return err
	}
	opts, err := r.options()
	if err != nil {
		return err
	}
	sess, err := r.reopen(sctx, cwd, url)
	if err != nil {
		return err
	}
	if err := r.applyAskMode(sctx, sess); err != nil {
		return err
	}
	if err := r.applyModel(sctx, sess.ConfigOptions, opts); err != nil {
		return err
	}
	r.rec.SessionID = r.sessionID
	r.save()
	r.recordHomeSession()
	r.noteMoved(cwd)

	before, statErr := changes.Stat(ctx, changes.Opts{Dir: cwd, Ignore: r.rt.Spec.Ignore})
	if statErr != nil {
		r.log.Info("could not list the files before the question", "err", statErr)
	}

	answer, err := r.askTurn(ctx)
	objects := checkStore(ctx, store, r.log)
	if err != nil {
		return err
	}

	if answer == "" {
		return failf(textNoAnswer)
	}

	var notes []string
	if statErr == nil {
		after, err := changes.Stat(ctx, changes.Opts{Dir: cwd, Ignore: r.rt.Spec.Ignore})
		if err != nil {
			r.log.Info("could not list the files after the question", "err", err)
		} else if paths := changes.Changed(before, after); len(paths) > 0 {
			notes = append(notes, fmt.Sprintf(noteAskChanged, strings.Join(paths, ", ")))
		}
	}
	if len(objects) > 0 {
		notes = append(notes, fmt.Sprintf(noteAskStore, strings.Join(objects, ". ")))
	}
	if len(notes) > 0 {
		note := "\n\n" + strings.Join(notes, "\n\n")
		answer = clipBytes(answer, max(maxAnswer-len(note), 0)) + note
	}

	_, err = r.postState(ctx, hostapi.RunStateReq{State: stateFinished, Answer: clipBytes(answer, maxAnswer)})
	return err
}

// a question can write the object store too, so its end is checked like a work run's
func (r *runner) storeBase(ctx context.Context, cwd string) *hoststate.Base {
	if !r.folder.Git {
		return nil
	}

	private, err := r.opts.Dir.SnapshotDir(r.start.Run)
	if err == nil {
		var git *changes.Base
		git, err = changes.StartGit(ctx, changes.Opts{Dir: cwd, Private: private, Index: r.opts.Dir.IndexPath(cwd)})
		if err == nil {
			return &hoststate.Base{Git: git}
		}
	}

	r.log.Info("could not take the stored objects before the question", "err", err)
	return nil
}

func (r *runner) reopen(ctx context.Context, cwd, url string) (acp.Session, error) {
	session := r.start.Resume.Session
	if !validSession(session) {
		return acp.Session{}, failf(textNoReopen)
	}

	sess, err := r.reopenVia(ctx, session, cwd, mcpServers(url))
	if errors.Is(err, errNoReopen) {
		return acp.Session{}, failf(textNoReopen)
	}
	if err != nil {
		if r.agentCtx.Err() != nil || ctx.Err() != nil {
			return acp.Session{}, r.agentFailure(ctx, err)
		}
		r.log.Info("could not reopen the session", "err", logErr(err))
		return acp.Session{}, failf(textNoReopen)
	}
	r.setSession(sess.SessionID)
	r.resumed = true
	return sess, nil
}

func (r *runner) askTurn(ctx context.Context) (string, error) {
	limit := time.AfterFunc(r.opts.AskTimeout, func() {
		r.deadline.Store(true)
		r.stop(textAskTimeout, cancelWait, stopGrace)
	})
	defer limit.Stop()

	text := askPrompt(*r.ask)
	if r.moved {
		text += "\n\n" + movedPrompt(r.rec.Cwd)
	}
	reason, err := r.prompt(r.agentCtx, text, false)
	r.checkGit(ctx)
	if err != nil {
		return "", r.agentFailure(r.agentCtx, err)
	}
	if r.stopping.Load() {
		return "", errStopped
	}

	switch reason {
	case acp.StopRefusal:
		return "", failf(textRefusal, r.rt.Spec.Name)
	case acp.StopCancelled:
		return "", failf(textCancelled, r.rt.Spec.Name)
	}
	return answerText(r.events.replyText()), nil
}

func answerText(s string) string {
	return clipBytes(strings.TrimSpace(strings.ReplaceAll(s, "\x00", "")), maxAnswer)
}

func (r *runner) waitAfter(bound time.Duration) bool {
	if r.after == nil {
		return true
	}

	var limit <-chan time.Time
	if bound > 0 {
		t := time.NewTimer(bound)
		defer t.Stop()
		limit = t.C
	}
	select {
	case <-r.after:
		return true
	case <-limit:
		return false
	case <-r.agentCtx.Done():
		return false
	}
}
