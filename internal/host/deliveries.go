package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
)

const (
	maxStepText  = 500
	maxStepFiles = 50
	maxSetFiles  = 50
	headsRef     = "refs/heads/"

	deliveryWorking = "working"

	textStepFailed = "Delivering stopped on %s: %v."
	textOverlap    = "Your uncommitted edits in %s overlap the agent's change. " +
		"Commit them, then try again, or apply without commit."
	textNeverCommitted = "The change touches %s, which Desklet never commits."
	textNoIdentity     = "Set user.name and user.email for %s."
	textSigning        = "Signing the commit did not finish on %s."
	textExtraCommits   = "%s does not have the commit these changes start from, so the merge would also bring %d other %s. " +
		"Pick %s or a branch made from it."
	textStartBranch     = "the branch the task started from"
	textTargetMoved     = "%s moved while merging. Try again."
	textTouched         = "%s is open in %s with uncommitted edits in %s. Commit or set them aside, then try again."
	textOpenElsewhere   = "%s is open in another worktree."
	textNotRestored     = "Updating %s in %s stopped, and its files could not be put back as they were: %v."
	textBranchExists    = "%s already exists on %s. Pick a new name."
	textSourceMoved     = "%s moved since the agent proposed this merge."
	textNoSourceBranch  = "The branch %s is not in %s on this computer."
	textBadBranch       = "%s is not a valid branch name."
	textConflicts       = "Merging into %s conflicts in %s."
	textPushRejected    = "%s has newer commits on %s. Pull them on %s, then push again."
	textRemoteExists    = "%s already has a branch named %s. Pick a new name."
	textSignIn          = "%s did not accept the sign-in on %s."
	textUnreachable     = "%s cannot be reached from %s."
	textNoRemote        = "%s has no remote to push to."
	textNoLFS           = "This folder uses Git LFS; install git-lfs on %s."
	textLFSConfig       = "The .lfsconfig file in this folder on %s differs from the commit. Commit or restore it, then push again."
	textNoGH            = "Install GitHub CLI (gh) on %s and sign in."
	textNotGitHub       = "%s is not on GitHub."
	textTwoRemotes      = "Pull requests between two remotes are not supported yet."
	textDeleteOpen      = "%s is open in %s."
	textDeleteMoved     = "%s moved since the merge; nothing was deleted."
	textDeleteNotMerged = "%s is no longer merged into %s; nothing was deleted."
	textCommitUnknown   = "This computer did not make the commit Desklet named; nothing was merged."
	textMergeGone       = "%s no longer holds the merge; nothing was pushed."
	textMergeUnknown    = "This computer did not make the merge Desklet named; nothing was pushed."
	textMergeMessage    = "Merge branch '%s' into %s"
	textMergeTask       = "Merge \"%s\" into %s"
	stepErrorStale      = "stale"
	textStepRefused     = "Desklet could not record the result of this step."
	textAboveLimit      = "This computer does not let Desklet %s from %s. " +
		"To allow it, run `desklet host folder deliver %s %s` on it."
)

var actionLimits = map[string]struct{ limit, verb string }{
	hostapi.ActionMerge:     {hoststate.DeliverMerge, "merge"},
	hostapi.ActionMergePush: {hoststate.DeliverPush, "push"},
	hostapi.ActionPR:        {hoststate.DeliverPR, "open pull requests"},
}

var (
	errNoResult = errors.New("an earlier step has no result")
)

// stepError carries the text the person reads; any other error is shown through textStepFailed
type stepError struct {
	text  string
	files []string
}

func (e *stepError) Error() string { return e.text }

func failText(files []string, format string, args ...any) *stepError {
	return &stepError{text: fmt.Sprintf(format, args...), files: files}
}

func (s *Supervisor) Deliver(c hostapi.DeliverCommand) {
	if !hoststate.ValidID(c.Delivery) || !hoststate.ValidID(c.Task) {
		s.log.Warn("skipped a delivery with a bad id")
		return
	}
	if !commitIDs(c) {
		s.log.Warn("skipped a delivery with a bad commit id")
		return
	}
	log := s.log.With("delivery", c.Delivery)

	s.records.Lock()
	d, known, err := s.opts.Dir.LoadDelivery(c.Delivery)
	if err == nil {
		if !known {
			d = s.newDelivery(c)
		}
		d.Rev++
		resend(&d, c)
		err = s.opts.Dir.SaveDelivery(d)
	}
	s.records.Unlock()
	if err != nil {
		log.Warn("could not save the delivery", "err", err)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.runs.Go(guarded(s.log, "a delivery", func() { s.settleDelivery(s.base, c.Delivery) }))
}

func commitIDs(c hostapi.DeliverCommand) bool {
	ids := []*string{c.Done.Commit, c.Done.Merge}
	if !c.Commit {
		ids = append(ids, &c.SourceSHA)
	}
	for _, id := range ids {
		if id != nil && !gitops.CommitID(*id) {
			return false
		}
	}
	return true
}

func (s *Supervisor) newDelivery(c hostapi.DeliverCommand) hoststate.Delivery {
	d := hoststate.Delivery{ID: c.Delivery, Run: c.Run, Task: c.Task, Action: c.Action, Commit: c.Commit,
		NewBranch: c.NewBranch && c.Commit, Source: c.Source, SourceSHA: c.SourceSHA, Target: c.Target,
		Message: c.Message, StartedAt: time.Now().UTC()}
	if c.PR != nil {
		d.PR = &hoststate.DeliveryPR{Title: c.PR.Title, Body: c.PR.Body, Base: c.PR.Base}
	}

	cfg, err := s.opts.Dir.LoadConfig()
	if err != nil {
		s.log.Warn("could not read the config", "err", err)
	}
	if f, ok := s.folder(c.Folder, cfg); ok {
		d.Folder, d.Label = f.Path, folderLabel(f)
	}
	return d
}

func folderLabel(f hoststate.Folder) string {
	if f.Label != "" {
		return f.Label
	}
	return filepath.Base(f.Path)
}

// resend takes the newer inputs of a repeated command; a saved failure is dropped, as the command retries it
func resend(d *hoststate.Delivery, c hostapi.DeliverCommand) {
	d.Resolution = nil
	if c.Resolution != nil {
		d.Resolution = &hoststate.DeliveryResolution{Set: c.Resolution.Set, Run: c.Resolution.Run}
	}
	if c.End != "" {
		d.End = c.End
	}
	d.Steps = slices.DeleteFunc(d.Steps, func(r hoststate.DeliveryStep) bool { return r.State != hostapi.StepDone })

	done := func(step string, r hoststate.DeliveryStep) {
		if _, saved := d.Result(step); !saved {
			r.Step, r.State, r.Posted = step, hostapi.StepDone, true
			d.SetResult(r)
		}
	}
	if c.Done.Commit != nil {
		done(hostapi.StepCommit, hoststate.DeliveryStep{CommitSHA: *c.Done.Commit})
	}
	if c.Done.Merge != nil {
		done(hostapi.StepMerge, hoststate.DeliveryStep{MergeSHA: *c.Done.Merge})
	}
	if c.Done.Push != nil && *c.Done.Push {
		done(hostapi.StepPush, hoststate.DeliveryStep{})
	}
	if c.Done.PR != nil {
		done(hostapi.StepPR, hoststate.DeliveryStep{PRURL: *c.Done.PR})
	}
}

func deliverySteps(d hoststate.Delivery) []string {
	var steps []string
	if d.Commit {
		steps = append(steps, hostapi.StepCommit)
	}
	steps = append(steps, hostapi.StepMerge)
	switch d.Action {
	case hostapi.ActionMergePush:
		steps = append(steps, hostapi.StepPush)
	case hostapi.ActionPR:
		steps = append(steps, hostapi.StepPush, hostapi.StepPR)
	}
	return steps
}

func (s *Supervisor) settleDelivery(ctx context.Context, id string) {
	log := s.log.With("delivery", id)
	d, ok := s.loadDelivery(id, log)
	if !ok {
		return
	}

	release, claimed := s.claimCopy(d.Task)
	if !claimed {
		if d.End != "" {
			log.Info("dropped an ended delivery while its task is busy", "end", d.End)
			s.closeDelivery(d, log)
			return
		}
		step := currentStep(d)
		s.postResult(ctx, d, hoststate.DeliveryStep{Step: step, State: hostapi.StepFailed, Error: textStillWorking}, log)
		return
	}
	defer release()

	// a delivery settled while this one waited for the claim leaves nothing or a newer record
	if d, ok = s.loadDelivery(id, log); !ok {
		return
	}
	if d.End != "" {
		s.endDelivery(ctx, d, log)
		return
	}

	if text := s.aboveLimit(d); text != "" {
		log.Info("refused a delivery above the folder's limit", "action", d.Action)
		s.postResult(ctx, d, hoststate.DeliveryStep{Step: currentStep(d), State: hostapi.StepFailed, Error: text}, log)
		return
	}

	keep := ""
	if d.Resolution != nil {
		keep = d.Resolution.Run
	}
	if err := restoreCopy(ctx, s.opts.Git, s.opts.Dir, s.run.Refs, d.Task, keep); err != nil {
		s.postResult(ctx, d, hoststate.DeliveryStep{Step: currentStep(d), State: hostapi.StepFailed, Error: err.Error()}, log)
		return
	}
	s.runSteps(ctx, d, log)
}

func (s *Supervisor) aboveLimit(d hoststate.Delivery) string {
	return s.folderLimit(d.Folder, d.Action)
}

func (s *Supervisor) folderLimit(folder, action string) string {
	cfg, err := s.opts.Dir.LoadConfig()
	if err != nil {
		return fmt.Sprintf(textStepFailed, s.hostName(), err)
	}
	i := slices.IndexFunc(cfg.Folders, func(f hoststate.Folder) bool { return f.Path == folder })
	if folder == "" || i < 0 {
		return fmt.Sprintf(textNoFolder, s.hostName())
	}

	need, ok := actionLimits[action]
	if !ok {
		need = actionLimits[hostapi.ActionMerge]
	}
	f := cfg.Folders[i]
	if f.Allows(need.limit) {
		return ""
	}
	return fmt.Sprintf(textAboveLimit, need.verb, folderLabel(f), folderLabel(f), need.limit)
}

func (s *Supervisor) runSteps(ctx context.Context, d hoststate.Delivery, log *slog.Logger) {
	for _, step := range deliverySteps(d) {
		res, saved := d.Result(step)
		if saved && res.Posted {
			switch res.State {
			case hostapi.StepDone:
				continue
			case hostapi.StepConflict:
				return
			}
			if d.Conflict == nil {
				s.dropDelivery(d, log)
			}
			return
		}

		if !saved {
			res = s.runStep(ctx, &d, step)
			s.checkBranches()
			if ctx.Err() != nil {
				log.Info("stopped a delivery, resuming on the next start", "step", step)
				return
			}
			d.SetResult(res)
			s.saveDelivery(d, log)
		}

		answer, ok := s.postResult(ctx, d, res, log)
		if !ok || res.State == hostapi.StepFailed {
			return
		}
		res.Posted = true
		d.SetResult(res)
		s.saveDelivery(d, log)
		if res.State == hostapi.StepConflict {
			return
		}

		switch answer {
		case deliveryWorking:
		case hostapi.StepDone:
			s.finishDelivery(ctx, d, log)
			return
		default:
			log.Info("Desklet ended the delivery", "step", step, "state", answer)
			s.closeDelivery(d, log)
			return
		}
	}
	s.finishDelivery(ctx, d, log)
}

// postResult reports one step; a failure, a refusal or an ended delivery drops the record, a lost connection, a
// conflict or a failure after one keeps it
func (s *Supervisor) postResult(ctx context.Context, d hoststate.Delivery, res hoststate.DeliveryStep,
	log *slog.Logger) (string, bool) {
	req := hostapi.StepReq{Step: res.Step, State: res.State, CommitSHA: res.CommitSHA, MergeSHA: res.MergeSHA,
		FastForward: res.FastForward, PRURL: res.PRURL, PRNumber: res.PRNumber, Set: res.Set,
		Error: reportText(res.Error, maxStepText), Files: res.Files[:min(len(res.Files), maxStepFiles)]}

	var answer string
	err := retryPost(ctx, s.run.Backoff, log, func(ctx context.Context) error {
		var err error
		answer, err = s.opts.API.DeliveryStep(ctx, d.ID, req)
		return err
	})
	switch {
	case errors.Is(err, hostapi.ErrRejected) && res.Error != textStepRefused:
		log.Warn("Desklet refused the step, posting it as failed", "step", res.Step, "state", res.State, "err", err)
		return s.postResult(ctx, d, hoststate.DeliveryStep{Step: res.Step, State: hostapi.StepFailed,
			Error: textStepRefused}, log)
	case errors.Is(err, hostapi.ErrNotWaiting), errors.Is(err, hostapi.ErrRejected):
		log.Warn("Desklet refused the step", "step", res.Step, "state", res.State, "err", err)
		s.dropDelivery(d, log)
		return "", false
	case err != nil:
		log.Warn("could not post the step, resuming on the next start", "step", res.Step, "state", res.State, "err", err)
		return "", false
	}

	log.Info("posted a delivery step", "step", res.Step, "state", res.State)
	switch {
	case res.State != hostapi.StepFailed:
	case d.Conflict != nil && res.Error != stepErrorStale:
		// a retry of the resolution needs the tips the set was computed from
		res.Posted = true
		d.SetResult(res)
		s.saveDelivery(d, log)
	default:
		s.dropDelivery(d, log)
	}
	return answer, true
}

func (s *Supervisor) finishDelivery(ctx context.Context, d hoststate.Delivery, log *slog.Logger) {
	s.watchPR(context.WithoutCancel(ctx), d, log)
	if err := s.removeCopy(context.WithoutCancel(ctx), hoststate.CopyAction{Folder: d.Folder, Task: d.Task}); err != nil {
		log.Warn("could not remove the delivered copy", "err", err)
	}
	s.closeDelivery(d, log)
}

// an earlier delivery's record of the same pull request is taken over
func (s *Supervisor) watchPR(ctx context.Context, d hoststate.Delivery, log *slog.Logger) {
	res, ok := d.Result(hostapi.StepPR)
	if d.Action != hostapi.ActionPR || !ok || res.State != hostapi.StepDone || res.PRNumber <= 0 {
		return
	}

	remote, err := s.opts.Git.Remote(ctx, d.Folder, d.Target)
	if err != nil || remote.URL == "" {
		log.Warn("could not read the pull request's remote, not watching it", "err", err)
		return
	}

	list, err := s.opts.Dir.PRs()
	if err != nil {
		log.Warn("could not read the pull requests", "err", err)
	}
	p := hoststate.PullRequest{Delivery: d.ID, Folder: d.Folder, Remote: remote.URL, Number: res.PRNumber,
		OpenedAt: time.Now().UTC()}
	for _, old := range list {
		if old.Number == res.PRNumber && samePath(old.Folder, d.Folder) && old.Delivery != d.ID {
			p.Seen, p.Reported = old.Seen, old.Reported
			if err := s.opts.Dir.DeletePR(old.Delivery); err != nil {
				log.Warn("could not remove the earlier pull request record", "err", err)
			}
		}
	}
	if err := s.opts.Dir.SavePR(p); err != nil {
		log.Warn("could not save the pull request", "err", err)
	}
}

func (s *Supervisor) endDelivery(ctx context.Context, d hoststate.Delivery, log *slog.Logger) {
	log.Info("ended a delivery", "end", d.End)
	if d.End == hostapi.EndLeft {
		s.finishDelivery(ctx, d, log)
		return
	}
	s.closeDelivery(d, log)
}

func (s *Supervisor) closeDelivery(d hoststate.Delivery, log *slog.Logger) {
	s.records.Lock()
	defer s.records.Unlock()
	if !s.dropDeliveryLocked(d, log) {
		return
	}

	if err := s.opts.Dir.DeleteDeliveryMerge(d.ID); err != nil {
		log.Warn("could not remove the delivery's merge", "err", err)
	}
}

func currentStep(d hoststate.Delivery) string {
	steps := deliverySteps(d)
	for _, step := range steps {
		if r, ok := d.Result(step); !ok || r.State != hostapi.StepDone {
			return step
		}
	}
	return steps[len(steps)-1]
}

func (s *Supervisor) loadDelivery(id string, log *slog.Logger) (hoststate.Delivery, bool) {
	s.records.Lock()
	defer s.records.Unlock()
	d, ok, err := s.opts.Dir.LoadDelivery(id)
	if err != nil {
		log.Warn("could not read the delivery", "err", err)
	}
	return d, ok && err == nil
}

// saveDelivery keeps the newer inputs a resend merged in while the steps ran
func (s *Supervisor) saveDelivery(d hoststate.Delivery, log *slog.Logger) {
	s.records.Lock()
	defer s.records.Unlock()
	if now, ok, err := s.opts.Dir.LoadDelivery(d.ID); err == nil && ok {
		d.Resolution, d.End, d.Rev = now.Resolution, now.End, now.Rev
	}
	if err := s.opts.Dir.SaveDelivery(d); err != nil {
		log.Warn("could not save the delivery", "err", err)
	}
}

func (s *Supervisor) dropDelivery(d hoststate.Delivery, log *slog.Logger) {
	s.records.Lock()
	defer s.records.Unlock()
	s.dropDeliveryLocked(d, log)
}

// a command that arrived after d was loaded owns the record, so it is kept for that command
func (s *Supervisor) dropDeliveryLocked(d hoststate.Delivery, log *slog.Logger) (dropped bool) {
	if now, ok, err := s.opts.Dir.LoadDelivery(d.ID); err == nil && ok && now.Rev != d.Rev {
		return false
	}
	if err := s.opts.Dir.DeleteDelivery(d.ID); err != nil {
		log.Warn("could not remove the delivery", "err", err)
		return false
	}
	return true
}

func (s *Supervisor) runStep(ctx context.Context, d *hoststate.Delivery, step string) hoststate.DeliveryStep {
	if text := s.aboveLimit(*d); text != "" {
		return hoststate.DeliveryStep{Step: step, State: hostapi.StepFailed, Error: text}
	}

	res := hoststate.DeliveryStep{Step: step, State: hostapi.StepDone}
	var err error
	switch step {
	case hostapi.StepCommit:
		// the folder is never left half-written: a stop waits for the step to finish
		res.CommitSHA, err = s.commitStep(context.WithoutCancel(ctx), d)
	case hostapi.StepMerge:
		res, err = s.mergeStep(ctx, d)
	case hostapi.StepPush:
		err = s.pushStep(ctx, *d)
	case hostapi.StepPR:
		res, err = s.prStep(ctx, *d)
	}
	if err == nil {
		return res
	}

	var se *stepError
	if !errors.As(err, &se) {
		home, _ := os.UserHomeDir()
		se = failText(nil, textStepFailed, s.hostName(), homeText(home, err.Error()))
	}
	return hoststate.DeliveryStep{Step: step, State: hostapi.StepFailed, Error: se.text, Files: se.files}
}

func (s *Supervisor) commitStep(ctx context.Context, d *hoststate.Delivery) (string, error) {
	cp, live, err := folders.Existing(ctx, d.Folder, d.Task)
	if err != nil {
		return "", err
	}
	w, recorded, err := s.opts.Dir.LoadWorktree(d.Task)
	if err != nil {
		return "", err
	}
	switch {
	case !live:
		return "", failText(nil, textCopyGone, s.hostName())
	case !recorded || w.Reviewed == "" || proc.SameBoot(w.LeftoverBoot):
		return "", failText(nil, folders.TextUnavailable)
	case w.Tampered:
		return "", failText(nil, folders.TextTampered)
	}
	cp = withRecordedBranch(s.opts.Dir, d.Task, cp)

	store, done, err := s.scratch("deliver-")
	if err != nil {
		return "", err
	}
	defer done()

	record := func(sha string) error {
		w.Committed, w.CommittedFor = sha, d.ID
		if err := s.opts.Dir.SaveWorktree(d.Task, w); err != nil {
			return err
		}
		d.CommitMade = sha
		s.saveDelivery(*d, s.log.With("delivery", d.ID))
		return nil
	}
	bases, err := baseStore(s.opts.Dir, d.Task, w)
	if err != nil {
		return "", err
	}
	sha, err := s.opts.Git.Commit(ctx, gitops.TaskCommit{Repo: d.Folder, Copy: cp.Path, Branch: cp.Branch, Base: w.Base,
		Snapshot: w.Snapshot, Start: w.Start, BaseStore: bases, Reviewed: w.Reviewed, Message: d.Message, Store: store,
		Made: d.CommitMade, Record: record})
	if sha != "" {
		w.Tip = sha
		if serr := s.opts.Dir.SaveWorktree(d.Task, w); serr != nil && err == nil {
			err = serr
		}
	}
	if err != nil {
		return "", s.commitError(*d, err)
	}
	return sha, nil
}

func (s *Supervisor) commitError(d hoststate.Delivery, err error) error {
	var overlap *gitops.OverlapError
	var forbidden *gitops.ForbiddenError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &overlap):
		return failText(overlap.Paths, textOverlap, strings.Join(overlap.Paths, ", "))
	case errors.As(err, &forbidden):
		return failText(nil, textNeverCommitted, forbidden.Path)
	case errors.Is(err, gitops.ErrNoIdentity):
		return failText(nil, textNoIdentity, d.Label)
	case errors.Is(err, gitops.ErrSigning):
		return failText(nil, textSigning, s.hostName())
	case errors.Is(err, gitops.ErrChanged):
		return failText(nil, folders.TextChanged)
	case errors.Is(err, gitops.ErrTampered):
		return failText(nil, folders.TextTampered)
	}
	return err
}

func (s *Supervisor) mergeStep(ctx context.Context, d *hoststate.Delivery) (hoststate.DeliveryStep, error) {
	res := hoststate.DeliveryStep{Step: hostapi.StepMerge, State: hostapi.StepDone}
	gctx := context.WithoutCancel(ctx)
	if err := s.opts.Git.ValidBranch(gctx, d.Target); err != nil {
		return res, failText(nil, textBadBranch, d.Target)
	}
	resolving := d.Resolution != nil && d.Resolution.Set != ""
	byRun := d.Resolution != nil && d.Resolution.Run != ""

	spec := gitops.MergeSpec{Repo: d.Folder, Target: d.Target}
	if d.Commit {
		commit, _ := d.Result(hostapi.StepCommit)
		w, _, err := s.opts.Dir.LoadWorktree(d.Task)
		if err != nil {
			return res, err
		}
		spec.Source, spec.Task, spec.NewBranch = commit.CommitSHA, true, d.NewBranch
		spec.Message = fmt.Sprintf(textMergeTask, commitSubject(d.Message), d.Target)
		spec.BaseBranch, spec.Upstream = w.BaseBranch, w.PRHead
		if err := ownCommit(w, d.ID, commit.CommitSHA); err != nil {
			return res, err
		}
	} else {
		sha, err := s.mergeSource(gctx, *d)
		if err != nil {
			if (resolving || byRun) && sha != "" {
				return res, failText(nil, stepErrorStale)
			}
			return res, err
		}
		spec.Source, spec.Message = sha, d.Message
		if spec.Message == "" {
			spec.Message = fmt.Sprintf(textMergeMessage, d.Source, d.Target)
		}
	}
	if spec.Source == "" {
		return res, errNoResult
	}

	created := func(bool) {}
	if spec.NewBranch {
		created = s.run.Refs.wrote(d.Folder, headsRef+d.Target, spec.Source)
	}
	var m gitops.MergeResult
	var err error
	if byRun {
		m.Old, m.New, err = s.resolvedMerge(gctx, *d, spec.Source, spec.Message)
	} else {
		m, err = s.opts.Git.Merge(gctx, spec)
	}
	created(s.landed(gctx, d.Folder, headsRef+d.Target, spec.Source, err))
	if err != nil {
		return res, s.mergeError(*d, err)
	}

	switch {
	case byRun:
	case resolving && !sameTips(d.Conflict, d.Resolution.Set, m.Conflicts):
		return res, failText(nil, stepErrorStale)
	case resolving:
		if m.New, err = s.resolveMerge(ctx, *d, m.Conflicts, spec.Message); err != nil {
			return res, err
		}
	case m.Conflicts != nil:
		return s.conflictStep(ctx, d, m.Conflicts)
	}

	if !m.AtNew {
		store, done, err := s.scratch("deliver-")
		if err != nil {
			return res, err
		}
		defer done()

		if err := s.opts.Dir.SaveDeliveryMerge(d.ID, m.New); err != nil {
			return res, err
		}
		moved := s.run.Refs.wrote(d.Folder, headsRef+d.Target, m.New)
		err = s.opts.Git.MoveRef(gctx, gitops.Move{Repo: d.Folder, Branch: d.Target, New: m.New, Old: m.Old, Store: store})
		moved(s.landed(gctx, d.Folder, headsRef+d.Target, m.New, err))
		if err != nil {
			return res, s.mergeError(*d, err)
		}
	} else if err := s.opts.Dir.SaveDeliveryMerge(d.ID, m.New); err != nil {
		return res, err
	}
	res.MergeSHA, res.FastForward = m.New, &m.FastForward
	return res, nil
}

func commitSubject(message string) string {
	subject, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	return strings.TrimSpace(subject)
}

// ownCommit refuses a commit the host did not make for this delivery, so a result from the server never names another
func ownCommit(w hoststate.Worktree, delivery, sha string) error {
	if sha == "" || sha != w.Committed || delivery != w.CommittedFor {
		return failText(nil, textCommitUnknown)
	}
	return nil
}

// mergeSource answers the current tip beside the error when the source moved
func (s *Supervisor) mergeSource(ctx context.Context, d hoststate.Delivery) (string, error) {
	if err := s.opts.Git.ValidBranch(ctx, d.Source); err != nil {
		return "", failText(nil, textBadBranch, d.Source)
	}
	sha, err := s.opts.Git.Resolve(ctx, d.Folder, d.Source)
	switch {
	case errors.Is(err, gitops.ErrNoBranch):
		return "", failText(nil, textNoSourceBranch, d.Source, d.Label)
	case err != nil:
		return "", err
	case sha != d.SourceSHA:
		return sha, failText(nil, textSourceMoved, d.Source)
	}
	return sha, nil
}

func sameTips(saved *hoststate.DeliveryConflict, set string, now *gitops.Conflicts) bool {
	return saved != nil && now != nil && saved.Set == set && saved.Target == now.Target && saved.Source == now.Source
}

func (s *Supervisor) conflictStep(ctx context.Context, d *hoststate.Delivery,
	set *gitops.Conflicts) (hoststate.DeliveryStep, error) {
	paths := make([]string, 0, len(set.Files))
	for _, f := range set.Files {
		paths = append(paths, f.Path)
	}
	if len(set.Files) > maxSetFiles {
		return hoststate.DeliveryStep{}, failText(paths, textConflicts, d.Target, strings.Join(paths, ", "))
	}

	id, err := s.uploadConflicts(ctx, *d, set)
	if err != nil {
		return hoststate.DeliveryStep{}, err
	}
	d.Conflict = &hoststate.DeliveryConflict{Set: id, Target: set.Target, Source: set.Source}
	return hoststate.DeliveryStep{Step: hostapi.StepMerge, State: hostapi.StepConflict, Set: id}, nil
}

func (s *Supervisor) uploadConflicts(ctx context.Context, d hoststate.Delivery, set *gitops.Conflicts) (string, error) {
	log := s.log.With("delivery", d.ID)
	post := func(fn func(context.Context) error) error { return retryPost(ctx, s.run.Backoff, log, fn) }

	req := hostapi.MergeSetReq{Owner: d.ID, TargetSHA: set.Target, SourceSHA: set.Source}
	for i, f := range set.Files {
		req.Files = append(req.Files, hostapi.MergeFile{N: i + 1, Path: f.Path, Kind: f.Kind,
			Mode: cmp.Or(f.Target.Mode, f.Source.Mode), EOL: f.EOL, BOM: f.BOM,
			Sizes: hostapi.MergeSizes{Base: sideSize(f.Base), Target: sideSize(f.Target), Source: sideSize(f.Source)}})
	}
	var id string
	err := post(func(ctx context.Context) error {
		var err error
		id, err = s.opts.API.CreateMergeSet(ctx, req)
		return err
	})
	if err != nil {
		return "", err
	}
	if d.Conflict != nil && d.Conflict.Set == id {
		return id, nil
	}

	for i, f := range set.Files {
		if f.Kind != gitops.KindText {
			continue
		}
		sides := []struct {
			name string
			side gitops.Side
		}{{hostapi.SideBase, f.Base}, {hostapi.SideTarget, f.Target}, {hostapi.SideSource, f.Source}}
		for _, v := range sides {
			if v.side.Mode == "" {
				continue
			}
			data, err := s.opts.Git.Blob(context.WithoutCancel(ctx), d.Folder, v.side.ID)
			if err != nil {
				return "", err
			}
			err = post(func(ctx context.Context) error { return s.opts.API.PutMergeFile(ctx, id, i+1, v.name, data) })
			if err != nil {
				return "", err
			}
		}
	}

	return id, post(func(ctx context.Context) error { return s.opts.API.CompleteMergeSet(ctx, id) })
}

func sideSize(s gitops.Side) *int64 {
	if s.Mode == "" {
		return nil
	}
	return &s.Size
}

func (s *Supervisor) resolveMerge(ctx context.Context, d hoststate.Delivery, set *gitops.Conflicts,
	message string) (string, error) {
	log := s.log.With("delivery", d.ID)
	post := func(fn func(context.Context) error) error { return retryPost(ctx, s.run.Backoff, log, fn) }

	var takes []hostapi.MergeTake
	err := post(func(ctx context.Context) error {
		var err error
		takes, err = s.opts.API.MergeResolution(ctx, d.Conflict.Set)
		return err
	})
	if err != nil {
		return "", err
	}

	r := gitops.Resolution{Take: map[string]string{}, Results: map[string][]byte{}, Message: message}
	for _, t := range takes {
		if t.N < 1 || t.N > len(set.Files) {
			return "", fmt.Errorf("%w: file %d", gitops.ErrOutsideSet, t.N)
		}
		path := set.Files[t.N-1].Path
		r.Take[path] = t.Take
		if t.Take != gitops.TakeResult {
			continue
		}

		err := post(func(ctx context.Context) error {
			var err error
			r.Results[path], err = s.opts.API.MergeResult(ctx, d.Conflict.Set, t.N)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	return s.opts.Git.WriteResolution(context.WithoutCancel(ctx), d.Folder, set, r)
}

func (s *Supervisor) mergeError(d hoststate.Delivery, err error) error {
	var extra *gitops.ExtraCommitsError
	var touched *gitops.TouchedError
	var written *changes.WriteError
	switch {
	case errors.As(err, &written) && !written.Restored:
		return failText(nil, textNotRestored, d.Target, d.Label, written.Err)
	case errors.As(err, &extra):
		base := extra.BaseBranch
		if base == "" {
			base = textStartBranch
		}
		other, noun := extra.Count-1, "commits"
		if other == 1 {
			noun = "commit"
		}
		return failText(nil, textExtraCommits, d.Target, other, noun, base)
	case errors.As(err, &touched):
		return failText(touched.Paths, textTouched, d.Target, d.Label, strings.Join(touched.Paths, ", "))
	case errors.Is(err, gitops.ErrMoved):
		return failText(nil, textTargetMoved, d.Target)
	case errors.Is(err, gitops.ErrOpenElsewhere):
		return failText(nil, textOpenElsewhere, d.Target)
	case errors.Is(err, gitops.ErrExists):
		return failText(nil, textBranchExists, d.Target, s.hostName())
	case errors.Is(err, gitops.ErrNoBranch):
		return failText(nil, textNoSourceBranch, d.Target, d.Label)
	case errors.Is(err, gitops.ErrBadBranch):
		return failText(nil, textBadBranch, d.Target)
	}
	return err
}

func (s *Supervisor) pushStep(ctx context.Context, d hoststate.Delivery) error {
	merge, _ := d.Result(hostapi.StepMerge)
	if merge.MergeSHA == "" {
		return errNoResult
	}

	made, err := s.opts.Dir.LoadDeliveryMerge(d.ID)
	if err != nil {
		return err
	}
	if made == "" || made != merge.MergeSHA {
		return failText(nil, textMergeUnknown)
	}
	held, err := s.opts.Git.Holds(ctx, d.Folder, d.Target, merge.MergeSHA)
	if err != nil && !errors.Is(err, gitops.ErrNoBranch) {
		return err
	}
	if !held {
		return failText(nil, textMergeGone, d.Target)
	}

	dst, err := s.opts.Git.PushDestination(ctx, d.Folder, d.Target)
	if err != nil {
		return s.pushError(d, dst, err)
	}
	pushed := s.run.Refs.wrote(d.Folder, "refs/remotes/"+dst.Remote+"/"+dst.Branch, merge.MergeSHA)
	_, err = s.opts.Git.Push(ctx, gitops.PushSpec{Repo: d.Folder, Branch: d.Target, Sha: merge.MergeSHA})
	pushed(s.landed(ctx, d.Folder, "refs/remotes/"+dst.Remote+"/"+dst.Branch, merge.MergeSHA, err))
	return s.pushError(d, dst, err)
}

func (s *Supervisor) pushError(d hoststate.Delivery, dst gitops.Destination, err error) error {
	host := s.hostName()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gitops.ErrNoRemote):
		return failText(nil, textNoRemote, d.Target)
	case errors.Is(err, gitops.ErrRejected):
		return failText(nil, textPushRejected, dst.Remote, dst.Branch, host)
	case errors.Is(err, gitops.ErrRemoteExists):
		return failText(nil, textRemoteExists, dst.Remote, dst.Branch)
	case errors.Is(err, gitops.ErrSignIn):
		return failText(nil, textSignIn, dst.Remote, host)
	case errors.Is(err, gitops.ErrUnreachable):
		return failText(nil, textUnreachable, dst.Remote, host)
	case errors.Is(err, gitops.ErrNoLFS):
		return failText(nil, textNoLFS, host)
	case errors.Is(err, gitops.ErrLFSConfig):
		return failText(nil, textLFSConfig, host)
	case errors.Is(err, gitops.ErrBadBranch):
		return failText(nil, textBadBranch, d.Target)
	}
	return err
}

func (s *Supervisor) prStep(ctx context.Context, d hoststate.Delivery) (hoststate.DeliveryStep, error) {
	res := hoststate.DeliveryStep{Step: hostapi.StepPR, State: hostapi.StepDone}
	if d.PR == nil {
		return res, errNoResult
	}
	if err := s.opts.Git.ValidBranch(ctx, d.PR.Base); err != nil {
		return res, failText(nil, textBadBranch, d.PR.Base)
	}
	if s.opts.Forge.Status(ctx) != forge.StateReady {
		return res, failText(nil, textNoGH, s.hostName())
	}

	pr, err := forge.Request(ctx, s.opts.Forge, s.opts.Git, forge.RequestSpec{Repo: d.Folder, Head: d.Target,
		Base: d.PR.Base, Title: d.PR.Title, Body: d.PR.Body})
	switch {
	case errors.Is(err, forge.ErrMissing):
		return res, failText(nil, textNoGH, s.hostName())
	case errors.Is(err, forge.ErrNotGitHub):
		remote, _ := s.opts.Git.Remote(ctx, d.Folder, d.Target)
		return res, failText(nil, textNotGitHub, cmp.Or(remote.Name, d.Target))
	case errors.Is(err, forge.ErrTwoRemotes):
		return res, failText(nil, textTwoRemotes)
	case errors.Is(err, gitops.ErrNoRemote):
		return res, failText(nil, textNoRemote, d.Target)
	case err != nil:
		return res, err
	case pr == nil:
		return res, errNoResult
	}
	res.PRURL, res.PRNumber = pr.URL, pr.Number
	return res, nil
}

func (s *Supervisor) scratch(prefix string) (dir string, done func(), err error) {
	return scratchDir(s.opts.Dir, prefix)
}

func scratchDir(state *hoststate.Dir, prefix string) (dir string, done func(), err error) {
	tmp := filepath.Join(state.Root(), "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", nil, fmt.Errorf("make the scratch folder: %w", err)
	}
	dir, err = os.MkdirTemp(tmp, prefix)
	if err != nil {
		return "", nil, fmt.Errorf("make the scratch folder: %w", err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func (s *Supervisor) reconcileDeliveries() {
	list, err := s.opts.Dir.Deliveries()
	if err != nil {
		s.log.Warn("could not read the deliveries", "err", err)
	}
	for _, d := range list {
		s.runs.Go(guarded(s.log, "a delivery", func() { s.settleDelivery(s.base, d.ID) }))
	}

	deletes, err := s.opts.Dir.BranchDeletes()
	if err != nil {
		s.log.Warn("could not read the branch deletions", "err", err)
	}
	for _, b := range deletes {
		s.runs.Go(guarded(s.log, "a branch deletion", func() { s.settleBranchDelete(s.base, b.Delivery) }))
	}
}

func (s *Supervisor) DeleteBranch(c hostapi.DeleteBranchCommand) {
	if !hoststate.ValidID(c.Delivery) {
		s.log.Warn("skipped a branch deletion with a bad id")
		return
	}
	log := s.log.With("delivery", c.Delivery)

	s.records.Lock()
	b, known, err := s.opts.Dir.LoadBranchDelete(c.Delivery)
	if err == nil && (!known || b.Attempt != c.Attempt) {
		b = hoststate.BranchDelete{Delivery: c.Delivery, Attempt: c.Attempt, Branch: c.Branch, Sha: c.Sha,
			Target: c.Target, At: time.Now().UTC()}
		cfg, cerr := s.opts.Dir.LoadConfig()
		if cerr != nil {
			log.Warn("could not read the config", "err", cerr)
		}
		if f, ok := s.folder(c.Folder, cfg); ok {
			b.Folder, b.Label = f.Path, folderLabel(f)
		} else {
			b.State, b.Error = hostapi.SourceDeleteFailed, fmt.Sprintf(textNoFolder, s.hostName())
		}
		err = s.opts.Dir.SaveBranchDelete(b)
	}
	s.records.Unlock()
	if err != nil {
		log.Warn("could not save the branch deletion", "err", err)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.runs.Go(guarded(s.log, "a branch deletion", func() { s.settleBranchDelete(s.base, c.Delivery) }))
}

func (s *Supervisor) settleBranchDelete(ctx context.Context, id string) {
	log := s.log.With("delivery", id)

	s.records.Lock()
	b, ok, err := s.opts.Dir.LoadBranchDelete(id)
	if err == nil && ok && b.State == "" {
		b.State, b.Error = s.deleteBranch(context.WithoutCancel(ctx), b)
		err = s.opts.Dir.SaveBranchDelete(b)
	}
	s.records.Unlock()
	if err != nil {
		log.Warn("could not keep the branch deletion", "err", err)
	}
	if !ok {
		return
	}

	req := hostapi.SourceDeleteReq{Attempt: b.Attempt, State: b.State, Error: clip(b.Error, maxStepText)}
	err = retryPost(ctx, s.run.Backoff, log, func(ctx context.Context) error {
		_, err := s.opts.API.SourceDeleted(ctx, id, req)
		return err
	})
	switch {
	case errors.Is(err, hostapi.ErrNotWaiting), errors.Is(err, hostapi.ErrRejected):
		log.Warn("Desklet refused the branch deletion", "state", b.State, "err", err)
	case err != nil:
		log.Warn("could not post the branch deletion, retrying on the next start", "state", b.State, "err", err)
		return
	default:
		log.Info("posted a branch deletion", "state", b.State)
	}

	s.records.Lock()
	defer s.records.Unlock()
	if now, found, err := s.opts.Dir.LoadBranchDelete(id); err == nil && found && now.Attempt != b.Attempt {
		return
	}
	if err := s.opts.Dir.DeleteBranchDelete(id); err != nil {
		log.Warn("could not remove the branch deletion", "err", err)
	}
}

func (s *Supervisor) deleteBranch(ctx context.Context, b hoststate.BranchDelete) (state, text string) {
	if text := s.folderLimit(b.Folder, hostapi.ActionMerge); text != "" {
		return hostapi.SourceDeleteFailed, text
	}
	for _, name := range []string{b.Branch, b.Target} {
		if err := s.opts.Git.ValidBranch(ctx, name); err != nil {
			return hostapi.SourceDeleteFailed, fmt.Sprintf(textBadBranch, name)
		}
	}

	deleted := s.run.Refs.wrote(b.Folder, headsRef+b.Branch, refDeleted)
	err := s.opts.Git.DeleteBranch(ctx, b.Folder, b.Branch, b.Sha, b.Target)
	deleted(s.landed(ctx, b.Folder, headsRef+b.Branch, refDeleted, err))
	s.checkBranches()

	home, _ := os.UserHomeDir()
	switch {
	case err == nil:
		return hostapi.SourceDeleted, ""
	case errors.Is(err, gitops.ErrMoved):
		return hostapi.SourceDeleteFailed, fmt.Sprintf(textDeleteMoved, b.Branch)
	case errors.Is(err, gitops.ErrNotMerged):
		return hostapi.SourceDeleteFailed, fmt.Sprintf(textDeleteNotMerged, b.Branch, b.Target)
	case errors.Is(err, gitops.ErrCheckedOut):
		where, _ := s.opts.Git.CheckedOut(ctx, b.Folder, b.Branch)
		if where == "" || samePath(where, b.Folder) {
			where = b.Label
		} else {
			where = display.ReportPath(home, where)
		}
		return hostapi.SourceDeleteFailed, fmt.Sprintf(textDeleteOpen, b.Branch, where)
	}
	return hostapi.SourceDeleteFailed, fmt.Sprintf(textStepFailed, s.hostName(), homeText(home, err.Error()))
}

func samePath(a, b string) bool {
	return folders.ResolveLoose(a) == folders.ResolveLoose(b)
}

// a write that changed the ref and then failed a later step keeps its exemption
func (s *Supervisor) landed(ctx context.Context, folder, ref, sha string, err error) bool {
	if err == nil {
		return true
	}

	now, rerr := s.opts.Git.RefAt(context.WithoutCancel(ctx), folder, ref)
	return rerr == nil && now == sha
}
