package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
)

const (
	copyApplied   = folders.ApplyApplied
	copyFailed    = folders.ApplyFailed
	copyDiscarded = "discarded"
	maxCopyError  = 500

	textNotRemoved   = "The copy could not be removed: %v."
	textCopyNoRecord = "Could not save the choice for these changes on the computer: %v."
	textBeforeKept   = "What the files held before is kept in %s."
	textRestartFirst = "Restart your Mac before you discard these changes: " +
		"a program from this task may still be running in them."
)

var errLeftover = errors.New("a process of the copy's last run may still be running")

func (s *Supervisor) Copy(c hostapi.CopyCommand) {
	_, known, err := s.opts.Dir.LoadCopyAction(c.Run)
	if err != nil {
		s.log.Warn("could not read the copy action", "run", c.Run, "err", err)
		return
	}
	if known {
		s.log.Debug("ignored a repeated copy command", "run", c.Run)
		return
	}

	cfg, err := s.opts.Dir.LoadConfig()
	if err != nil {
		s.log.Warn("could not read the config", "err", err)
	}
	a := hoststate.CopyAction{Run: c.Run, Task: c.Task, Kind: c.Kind, StartedAt: time.Now().UTC()}
	folder, ok := s.folder(c.Folder, cfg)
	switch {
	case ok:
		a.Folder = folder.Path
	case c.Kind == hostapi.KindDiscard:
		a.State = copyDiscarded
	default:
		a.State, a.Error = copyFailed, fmt.Sprintf(textNoFolder, s.hostName())
	}
	if err := s.opts.Dir.SaveCopyAction(a); err != nil {
		a.State, a.Error = copyFailed, fmt.Sprintf(textCopyNoRecord, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.runs.Go(guarded(s.log, "a copy action", func() { s.settleCopy(s.base, a) }))
}

func (s *Supervisor) settleCopy(ctx context.Context, a hoststate.CopyAction) {
	log := s.log.With("run", a.Run, "task", a.Task)
	if a.State == "" || removes(a.State) {
		release, claimed := s.claimCopy(a.Task)
		switch {
		case claimed:
			var known bool
			if a, known = s.reloadCopy(a, log); !known {
				release()
				return
			}
			// the folder is never left half-written: a stop waits for the apply to finish
			a = s.actOnCopy(context.WithoutCancel(ctx), a, log)
			release()
		case a.State == "":
			a.State, a.Error = copyFailed, textStillWorking
		}
	}

	req := hostapi.CopyReq{State: a.State, Files: a.Files, Error: reportText(a.Error, maxCopyError), Staged: a.Staged,
		Unstaged: a.Unstaged}
	err := retryPost(ctx, s.run.Backoff, log, func(ctx context.Context) error {
		_, err := s.opts.API.Copy(ctx, a.Run, req)
		return err
	})
	switch {
	case errors.Is(err, hostapi.ErrRunEnded), errors.Is(err, hostapi.ErrRejected):
		log.Warn("Desklet refused the copy result", "state", a.State, "err", err)
	case err != nil:
		log.Warn("could not report the copy result, retrying on the next connection", "err", err)
		return
	}
	if err := s.opts.Dir.DeleteCopyAction(a.Run); err != nil {
		log.Warn("could not remove the copy action", "err", err)
	}
}

// an earlier session may have finished the action while this one waited for the claim
func (s *Supervisor) reloadCopy(a hoststate.CopyAction, log *slog.Logger) (hoststate.CopyAction, bool) {
	cur, known, err := s.opts.Dir.LoadCopyAction(a.Run)
	if err != nil {
		log.Warn("could not read the copy action", "err", err)
		return a, true
	}
	return cur, known
}

func (s *Supervisor) claimCopy(task string) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		wait := s.copies.held(task)
		if wait == nil {
			var busy bool
			if wait, busy = s.copyBusy(task); busy {
				return nil, false
			}
		}
		if wait == nil {
			if release, ok := s.copies.take(task); ok {
				return release, true
			}
			continue
		}
		s.mu.Unlock()
		<-wait
		s.mu.Lock()
	}
}

type copyLocks struct {
	mu    sync.Mutex
	tasks map[string]chan struct{}
}

func newCopyLocks() *copyLocks {
	return &copyLocks{tasks: map[string]chan struct{}{}}
}

func (l *copyLocks) held(task string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tasks[task]
}

func (l *copyLocks) take(task string) (release func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tasks[task] != nil {
		return nil, false
	}

	done := make(chan struct{})
	l.tasks[task] = done
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.tasks, task)
		close(done)
	}, true
}

func (l *copyLocks) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Sorted(maps.Keys(l.tasks))
}

// a run posting its final state, or ended or stopping but still shutting its agent down, is waited for
func (s *Supervisor) copyBusy(task string) (wait <-chan struct{}, busy bool) {
	if s.asking[task] > 0 {
		return nil, true
	}
	for _, r := range s.active {
		if r.rec.Task != task {
			continue
		}
		select {
		case <-r.done:
			continue
		default:
		}
		if posting := r.ending.Load(); posting != nil {
			wait = *posting
			continue
		}
		if !r.stopping.Load() && !terminal(r.lastState()) {
			return nil, true
		}
		wait = r.done
	}
	return wait, false
}

func (s *Supervisor) actOnCopy(ctx context.Context, a hoststate.CopyAction, log *slog.Logger) hoststate.CopyAction {
	if a.State == "" {
		a = s.applyCopy(ctx, a)
		if err := s.opts.Dir.SaveCopyAction(a); err != nil {
			log.Warn("could not save the copy result", "err", err)
		}
	}
	if !removes(a.State) {
		return a
	}

	if err := s.removeCopy(ctx, a); err != nil {
		log.Warn("could not remove the copy", "err", err)
		if a.State == copyApplied {
			return a
		}
		a.State, a.Files, a.Error = copyFailed, nil, fmt.Sprintf(textNotRemoved, err)
		if errors.Is(err, errLeftover) {
			a.Error = textRestartFirst
		}
		if err := s.opts.Dir.SaveCopyAction(a); err != nil {
			log.Warn("could not save the copy result", "err", err)
		}
	}
	return a
}

func (s *Supervisor) applyCopy(ctx context.Context, a hoststate.CopyAction) hoststate.CopyAction {
	if a.Kind == hostapi.KindDiscard {
		a.State = copyDiscarded
		return a
	}

	cp, ok, err := folders.Existing(ctx, a.Folder, a.Task)
	if err != nil || !ok {
		a.State, a.Error = copyFailed, fmt.Sprintf(textCopyGone, s.hostName())
		return a
	}
	if err := restoreCopy(ctx, s.opts.Git, s.opts.Dir, s.run.Refs, a.Task, ""); err != nil {
		a.State, a.Error = copyFailed, err.Error()
		return a
	}
	w, recorded, err := s.opts.Dir.LoadWorktree(a.Task)
	if err != nil || !recorded {
		a.State, a.Error = copyFailed, folders.TextUnavailable
		return a
	}
	if w.Reviewed == "" || proc.SameBoot(w.LeftoverBoot) {
		s.log.Warn("the copy has no review to apply", "run", a.Run)
		a.State, a.Error = copyFailed, folders.TextUnavailable
		return a
	}

	store, done, err := s.scratch("apply-")
	if err != nil {
		a.State, a.Error = copyFailed, err.Error()
		return a
	}

	bases, err := baseStore(s.opts.Dir, a.Task, w)
	if err != nil {
		done()
		a.State, a.Error = copyFailed, err.Error()
		return a
	}
	res := s.opts.Worktrees.Apply(ctx, folders.ApplyOpts{Repo: a.Folder, Copy: cp.Path, Base: w.Base, Reviewed: w.Reviewed,
		Tampered: w.Tampered, Store: store, BaseStore: bases})
	a.State, a.Files, a.Error = res.State, res.Files, res.Error
	a.Staged, a.Unstaged = res.Staged, res.Unstaged

	// a half-written folder has its earlier files only in the store
	if res.Unrestored {
		a.Error = fmt.Sprintf(textBeforeKept, store) + " " + res.Error
		return a
	}
	done()
	return a
}

func (s *Supervisor) removeCopy(ctx context.Context, a hoststate.CopyAction) error {
	if a.Folder == "" {
		return nil
	}

	w, recorded, err := s.opts.Dir.LoadWorktree(a.Task)
	if err != nil {
		return err
	}
	if proc.SameBoot(w.LeftoverBoot) {
		return errLeftover
	}
	cp, live, err := folders.Existing(ctx, a.Folder, a.Task)
	if err != nil {
		return err
	}
	if w.Branch != "" {
		cp.Branch = w.Branch
	}
	if !live {
		cp.Path = w.Path
	}

	if live || recorded {
		if _, err := s.opts.Worktrees.Remove(ctx, a.Folder, cp, func() bool { return false }); err != nil {
			return err
		}
	}
	if err := s.opts.Dir.DeleteWorktree(a.Task); err != nil {
		return err
	}
	if cp.Path != "" {
		if err := os.Remove(s.opts.Dir.IndexPath(cp.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove the copy's index: %w", err)
		}
	}
	return nil
}

// the copy may have another branch or a detached HEAD checked out, yet the task owns only its recorded one
func withRecordedBranch(dir *hoststate.Dir, task string, cp folders.Copy) folders.Copy {
	if w, _, err := dir.LoadWorktree(task); err == nil && w.Branch != "" {
		cp.Branch = w.Branch
	}
	return cp
}

func (s *Supervisor) reconcileCopies() {
	list, err := s.opts.Dir.CopyActions()
	if err != nil {
		s.log.Warn("could not read the copy actions", "err", err)
		return
	}
	for _, a := range list {
		s.runs.Go(guarded(s.log, "a copy action", func() { s.settleCopy(s.base, a) }))
	}
}

func removes(state string) bool {
	return state == copyApplied || state == copyDiscarded
}
