package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/report"
	"github.com/desklet-io/desklet/internal/review"
)

const (
	reviewRulesPath         = ".desklet/review.toml"
	reconcileChangesTimeout = 60 * time.Second
	maxUnavailable          = 200
	shortSHA                = 7
	statusBase              = "Comparing changes from %s"
	statusUncommitted       = "%s had uncommitted changes; only the agent's changes are shown"
	statusReport            = "Writing the report"
	errorMoved              = "%s changed files while it wrote the report; they are included in the changes."
	textRefused             = "Desklet refused the list of files"
	textStartFolder         = "the folder as it was when the run started"
	textNotFrozen           = "the agent could not be paused, so its files may have changed after the check"
	textUnread              = "the changes could not be read in time, so the agent was resumed"
	textStoreFailed         = "The stored objects could not be checked"
	errorUncontained        = "Desklet could not pause or stop all of the agent's processes, " +
		"so its files may change after the review."
	errorCannotApply = "This copy cannot be applied: discard it."

	defaultReportTimeout = 10 * time.Minute
	defaultFrozenRead    = 10 * time.Minute
	maxManifest          = 1 << 20
	maxLastMessage       = 4000
	maxLinkHops          = 40
)

var (
	errNoCopyRecord = errors.New("the copy's starting point was lost")
	errManifestLink = errors.New("the manifest is a link")
)

type reviewAPI interface {
	Changes(ctx context.Context, run string, req hostapi.ChangesReq) (bool, error)
	PutPatch(ctx context.Context, run string, patch []byte) error
	Report(ctx context.Context, run string, report json.RawMessage) (string, error)
}

type facts struct {
	set         *changes.Set
	files       []review.File
	deps        []review.Dependency
	sources     []review.Dependency
	links       []string
	patch       changes.Patch
	unavailable string
	objects     []string
}

func (r *runner) takeBase(ctx context.Context, cwd string, made *folders.Base) {
	base := &hoststate.Base{}
	r.rec.Base = base

	private, err := r.opts.Dir.SnapshotDir(r.start.Run)
	if err != nil {
		base.Unavailable = unavailableText(err)
		return
	}

	inGit := r.folder.Git
	if inGit {
		var task *changes.Commit
		var start, store string
		if task, start, store, err = r.taskBase(cwd, made); err == nil {
			if task != nil {
				for _, note := range r.prepareCopy(ctx, cwd, task.Tree, store) {
					r.events.status(note)
				}
			}
			base.Git, err = changes.StartGit(ctx, changes.Opts{Dir: cwd, Private: private,
				Index: r.opts.Dir.IndexPath(cwd), TaskBase: task, Branch: r.rec.Branch, Sensitive: sensitive,
				Start: start, BaseStore: store, Attributes: r.mergeAttributes()})
		}
		if err == nil && r.merge != nil {
			base.Git.Revision = r.merge.Target
		}
		inGit = !errors.Is(err, changes.ErrNotTop)
	}
	if !inGit {
		base.Folder, err = changes.StartFolder(ctx, changes.Opts{Dir: cwd, Private: private, Ignore: r.rt.Spec.Ignore})
	}
	if err != nil {
		r.log.Info("could not take the base", "err", err)
		*base = hoststate.Base{Unavailable: unavailableText(err)}
		return
	}

	r.rules, r.rulesErr = loadRules(ctx, base, r.folder.Rules)
}

func (r *runner) taskBase(cwd string, made *folders.Base) (base *changes.Commit, start, store string, err error) {
	if !r.folder.Copies {
		return nil, "", "", nil
	}

	task := r.start.Task.ID
	var w hoststate.Worktree
	if made == nil || r.merge != nil {
		var ok bool
		w, ok, err = r.opts.Dir.LoadWorktree(task)
		if err != nil {
			r.log.Warn("could not read the copy's record", "err", err)
		}
		if !ok && r.merge == nil {
			return nil, "", "", errNoCopyRecord
		}
	} else {
		w = newWorktree(r.folder.Path, folders.Copy{Path: cwd, Branch: r.rec.Branch, Base: made})
		if r.start.PullRequest != nil {
			w.PRHead = made.Start
		}
		if err := r.opts.Dir.SaveWorktree(task, w); err != nil {
			r.log.Warn("could not save the copy's record", "err", err)
		}
	}

	if r.merge != nil {
		store, err = r.opts.Dir.BaseStore(task)
		return &r.merge.Base, r.merge.Tip, store, err
	}
	if store, err = baseStore(r.opts.Dir, task, w); err != nil {
		return nil, "", "", err
	}
	c := w.Base
	return &c, w.Start, store, nil
}

func baseStore(dir *hoststate.Dir, task string, w hoststate.Worktree) (string, error) {
	if w.Start == "" {
		return "", nil
	}
	return dir.BaseStore(task)
}

func copyWorktrees(dir *hoststate.Dir) *folders.Worktrees {
	return &folders.Worktrees{Snapshot: copyBase, Store: dir.BaseStore, Recorded: func(task string) (folders.Base, bool) {
		w, ok, err := dir.LoadWorktree(task)
		if err != nil || !ok {
			return folders.Base{}, false
		}
		return folders.Base{Commit: w.Base.Commit, Tree: w.Base.Tree, Start: w.Start, Snapshot: w.Snapshot,
			Branch: w.BaseBranch}, true
	}}
}

func copyBase(ctx context.Context, repo, store string) (*folders.Base, error) {
	c, head, err := changes.Snapshot(ctx, changes.Opts{Dir: repo, BaseStore: store})
	if errors.Is(err, changes.ErrTooLarge) || errors.Is(err, changes.ErrSparse) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &folders.Base{Commit: c.Commit, Tree: c.Tree, Start: head}, nil
}

func (r *runner) newFiles(f facts) bool {
	if !r.folder.Copies || f.set == nil || r.merge != nil {
		return len(f.files) > 0
	}

	w, ok, err := r.opts.Dir.LoadWorktree(r.start.Task.ID)
	if err != nil || !ok {
		return len(f.files) > 0
	}
	if w.Reviewed == "" {
		return len(f.files) > 0
	}
	return f.set.Tree != w.Reviewed
}

func (r *runner) keepReviewed(f facts) {
	if !r.folder.Copies {
		return
	}

	task := r.start.Task.ID
	w, ok, err := r.opts.Dir.LoadWorktree(task)
	if err != nil || !ok {
		r.log.Warn("could not read the copy's record", "err", err)
		return
	}

	w.Reviewed, w.Tampered = "", false
	if r.merge == nil {
		w.Committed, w.CommittedFor = "", ""
	}
	if f.set != nil && !r.uncontained {
		w.Reviewed, w.Tampered = f.set.Tree, len(f.set.Tampered) > 0
	}
	if err := r.opts.Dir.SaveWorktree(task, w); err != nil {
		r.log.Warn("could not save the reviewed copy", "err", err)
	}
}

func (r *runner) baseStatus() {
	b := r.rec.Base
	if b == nil || b.Git == nil || b.Git.Head == "" && b.Git.Commit == "" {
		return
	}

	sha, uncommitted := strings.CutSuffix(b.Git.Revision, "+uncommitted")
	r.events.status(fmt.Sprintf(statusBase, sha[:min(len(sha), shortSHA)]))
	if uncommitted {
		r.events.status(fmt.Sprintf(statusUncommitted, r.folder.Label))
	}
}

func sensitive(p string) bool {
	return slices.ContainsFunc(review.Classify(p, review.Default()).Flags, func(f string) bool {
		return f == review.KindRunsCode || f == review.KindAgentRules || f == review.KindSecretsRisk
	})
}

func loadRules(ctx context.Context, base *hoststate.Base, local string) (review.Rules, error) {
	data := []byte(local)
	if base.Git != nil {
		var err error
		data, err = base.Git.ReadCommitted(ctx, reviewRulesPath)
		if errors.Is(err, fs.ErrNotExist) {
			return review.Default(), nil
		}
		if err != nil {
			return review.Default(), fmt.Errorf("%w: %w", review.ErrRulesUnreadable, err)
		}
	}

	rules, err := review.Parse(data)
	if err != nil {
		return review.Default(), err
	}
	return rules, nil
}

func unavailableText(err error) string {
	switch {
	case errors.Is(err, changes.ErrTooLarge):
		return "the folder has too many new files"
	case errors.Is(err, changes.ErrSparse):
		return "the folder is a sparse checkout"
	}
	return clip(err.Error(), maxUnavailable)
}

func (f facts) unchanged() bool {
	return f.unavailable == "" && f.set != nil && len(f.set.Files) == 0 && f.set.Skipped == 0 &&
		len(f.set.Nested) == 0 && len(f.set.Tampered) == 0 && len(f.set.IgnoredShown) == 0 &&
		len(f.set.Uncompared) == 0 && !f.set.UncomparedTooMany && len(f.set.Staged) == 0 && len(f.objects) == 0
}

func checkStore(ctx context.Context, base *hoststate.Base, log *slog.Logger) []string {
	if base == nil || base.Git == nil || base.Unavailable != "" {
		return nil
	}

	rep, err := base.Git.CheckStore(ctx)
	if err != nil {
		log.Warn("could not check the stored objects", "err", err)
		return []string{textStoreFailed}
	}
	if !rep.Empty() {
		log.Warn("the stored objects changed during the run", "forged", len(rep.Forged), "lost", len(rep.Lost),
			"packs", len(rep.Packs), "caches", len(rep.Caches), "alternates", rep.Alternates, "unchecked", rep.Unchecked)
	}
	return storeParts(rep)
}

func storeParts(rep changes.StoreReport) []string {
	var parts []string
	switch n := len(rep.Forged); {
	case n == 1:
		parts = append(parts, "Set aside a stored object that did not match its id in .git/desklet-removed")
	case n > 1:
		parts = append(parts, fmt.Sprintf("Set aside %d stored objects that did not match their ids in .git/desklet-removed", n))
	}
	switch n := len(rep.Lost); {
	case n == 1:
		parts = append(parts, "1 replaced stored object is gone: run git fetch to get it back")
	case n > 1:
		parts = append(parts, fmt.Sprintf("%d replaced stored objects are gone: run git fetch to get them back", n))
	}
	switch n := len(rep.Packs); {
	case n == 1:
		parts = append(parts, "Set aside a pack of stored objects that failed its check in .git/desklet-removed")
	case n > 1:
		parts = append(parts, fmt.Sprintf("Set aside %d packs of stored objects that failed their check in .git/desklet-removed", n))
	}
	if len(rep.Links) > 0 {
		parts = append(parts, "Moved a link found in .git/objects to .git/desklet-removed")
	}
	for _, c := range rep.Caches {
		parts = append(parts, "Removed a forged "+c)
	}
	if rep.Alternates {
		parts = append(parts, "Restored .git/objects/info/alternates")
	}
	if rep.Unchecked {
		parts = append(parts, "Not every stored object could be checked")
	}
	return parts
}

func computeFacts(ctx context.Context, base *hoststate.Base, rules review.Rules) facts {
	if base.Unavailable != "" {
		return facts{unavailable: base.Unavailable}
	}

	var set *changes.Set
	var err error
	switch {
	case base.Git != nil:
		base.Git.Sensitive = sensitive
		set, err = base.Git.End(ctx)
	case base.Folder != nil:
		set, err = base.Folder.End(ctx)
	default:
		err = errors.New("no base was taken")
	}
	if err != nil {
		return facts{unavailable: unavailableText(err)}
	}

	patch, err := set.Patch(ctx, patchOpts())
	if err != nil {
		return facts{unavailable: unavailableText(err)}
	}

	f := facts{set: set, patch: patch}
	for _, cf := range set.Files {
		c := review.Classify(cf.Path, rules)
		for _, flag := range c.Flags {
			if !slices.Contains(cf.Flags, flag) {
				cf.Flags = append(cf.Flags, flag)
			}
		}
		f.files = append(f.files, review.File{File: cf, Flows: c.Flows, Test: c.Test, Code: c.Code})
	}
	f.deps, f.sources = manifests(ctx, base, set, f.files)
	f.links = links(ctx, base, set, f.files)
	return f
}

func manifests(
	ctx context.Context, base *hoststate.Base, set *changes.Set, files []review.File,
) (deps, sources []review.Dependency) {
	for i := range files {
		f := &files[i]
		if f.Status == changes.StatusDeleted || !review.Manifest(f.Path) {
			continue
		}

		// a manifest the review cannot read may still hold install scripts the tools run
		before, after, err := manifestTexts(ctx, base, set, f.File)
		if err != nil {
			addFlag(f, review.KindRunsCode)
			continue
		}

		for _, name := range review.NewDependencies(f.Path, before, after) {
			deps = append(deps, review.Dependency{Name: name, File: f.Path})
		}
		for _, desc := range review.SourceChanges(f.Path, before, after) {
			sources = append(sources, review.Dependency{Name: desc, File: f.Path})
		}
		if review.ScriptsChanged(f.Path, before, after) {
			addFlag(f, review.KindRunsCode)
		}
	}
	return deps, sources
}

func addFlag(f *review.File, flag string) {
	if !slices.Contains(f.Flags, flag) {
		f.Flags = append(f.Flags, flag)
	}
}

func manifestTexts(
	ctx context.Context, base *hoststate.Base, set *changes.Set, f changes.File,
) (before, after []byte, err error) {
	if f.Mode == changes.ModeLink {
		return nil, nil, errManifestLink
	}
	if f.Binary {
		return nil, nil, errors.New("binary manifest")
	}

	if f.Status != changes.StatusAdded {
		old := f.Path
		if f.OldPath != "" {
			old = f.OldPath
		}

		switch {
		case base.Git != nil:
			before, err = base.Git.ReadBase(ctx, old)
		case base.Folder != nil:
			before, err = base.Folder.ReadBase(old)
		}
		if err != nil {
			return nil, nil, err
		}
	}

	switch {
	case base.Git != nil:
		after, err = base.Git.ReadAt(ctx, set.Tree, f.Path)
		if err == nil && len(after) > maxManifest {
			err = errors.New("manifest too large")
		}
	case base.Folder != nil:
		after, err = readManifest(base.Folder.Dir, filepath.FromSlash(f.Path))
	default:
		err = errors.New("no base was taken")
	}
	return before, after, err
}

func readManifest(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	st, err := root.Lstat(name)
	switch {
	case err != nil:
		return nil, err
	case st.Mode()&fs.ModeSymlink != 0:
		return nil, errManifestLink
	case !st.Mode().IsRegular():
		return nil, errors.New("not a regular file")
	}
	// a FIFO swapped in after the stat must not block the open
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if st, err := file.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxManifest {
		return nil, errors.New("not a readable manifest")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxManifest+1))
	if err != nil || len(data) > maxManifest {
		return nil, errors.New("not a readable manifest")
	}
	return data, nil
}

func links(ctx context.Context, base *hoststate.Base, set *changes.Set, files []review.File) []string {
	target, done := linkTargets(ctx, base, set)
	if target == nil {
		return nil
	}
	defer done()

	known := map[string]string{}
	lookup := func(p string) (string, bool) {
		if t, ok := known[p]; ok {
			return t, t != ""
		}
		t, ok := target(p)
		known[p] = t
		return t, ok
	}

	var out []string
	for _, f := range files {
		if f.Status == changes.StatusDeleted || f.Mode != changes.ModeLink {
			continue
		}
		if t, ok := lookup(f.Path); ok && linkLeaves(f.Path, t, lookup) {
			out = append(out, f.Path)
		}
	}
	slices.Sort(out)
	return out
}

func linkTargets(ctx context.Context, base *hoststate.Base, set *changes.Set) (target func(string) (string, bool),
	done func()) {
	switch {
	case base.Git != nil:
		l, err := base.Git.OpenLinks(ctx, set.Tree)
		if err != nil {
			return nil, nil
		}
		return l.Target, l.Close
	case base.Folder != nil:
		root, err := os.OpenRoot(base.Folder.Dir)
		if err != nil {
			return nil, nil
		}
		return func(p string) (string, bool) {
			name := filepath.FromSlash(p)
			if fi, err := root.Lstat(name); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
				return "", false
			}
			t, err := root.Readlink(name)
			return filepath.ToSlash(t), err == nil && t != ""
		}, func() { _ = root.Close() }
	}
	return nil, nil
}

func linkLeaves(p, target string, lookup func(string) (string, bool)) bool {
	var dir []string
	if d := path.Dir(p); d != "." {
		dir = strings.Split(d, "/")
	}
	if absTarget(target) {
		return true
	}

	todo := strings.Split(target, "/")
	for hops := 0; len(todo) > 0; {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(dir) == 0 {
				return true
			}
			dir = dir[:len(dir)-1]
			continue
		}

		dir = append(dir, c)
		t, ok := lookup(strings.Join(dir, "/"))
		if !ok {
			continue
		}
		hops++
		if hops > maxLinkHops || absTarget(t) {
			return true
		}
		dir = dir[:len(dir)-1]
		todo = append(strings.Split(t, "/"), todo...)
	}
	return false
}

func absTarget(target string) bool {
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) {
		return true
	}
	return len(target) >= 2 && target[1] == ':' && (target[0]|0x20 >= 'a' && target[0]|0x20 <= 'z')
}

func patchOpts() changes.PatchOpts {
	return changes.PatchOpts{
		Secret:   review.SecretFile,
		Lockfile: review.Lockfile,
		Redact:   review.RedactPatchLines,
		Scan: func(added []changes.Line) []changes.Finding {
			lines := make([]review.Line, len(added))
			for i, l := range added {
				lines[i] = review.Line{N: l.N, Text: l.Text}
			}

			found := review.ScanAdded(lines)
			out := make([]changes.Finding, len(found))
			for i, f := range found {
				out[i] = changes.Finding{Line: f.Line, Kind: f.Kind}
			}
			return out
		},
	}
}

func (f facts) input(rules review.Rules, rulesErr error) review.Input {
	in := review.Input{Files: f.files, Dependencies: f.deps, Sources: f.sources, Secrets: f.patch.Findings, Rules: rules,
		RulesError: rulesErr, Unavailable: f.unavailable, Objects: f.objects, Links: f.links}
	if f.set != nil {
		in.Skipped, in.Nested, in.Info, in.Diverged, in.Tampered = f.set.Skipped, f.set.Nested, f.set.Info,
			f.set.Diverged, f.set.Tampered
		in.Ignored, in.Uncompared, in.UncomparedTooMany = f.set.IgnoredShown, f.set.Uncompared, f.set.UncomparedTooMany
		in.Staged = f.set.Staged
		in.Hidden = review.HiddenCode(f.set)
	}
	return in
}

func changesReq(base *hoststate.Base, f facts, signals []review.Signal, mode string, copied bool) hostapi.ChangesReq {
	req := hostapi.ChangesReq{Files: []hostapi.ChangedFile{}, Signals: []hostapi.Signal{}}
	for _, s := range review.ForMode(signals, mode) {
		req.Signals = append(req.Signals, hostapi.Signal{Kind: s.Kind, Level: s.Level, Detail: s.Detail, Paths: s.Paths})
	}
	if mode == review.ModeOff {
		if copied && f.unavailable == "" {
			req.FilesChanged = new(len(f.files))
		}
		return req
	}

	if base.Git != nil {
		req.BaseRevision = base.Git.Revision
	}
	for _, rf := range f.files {
		req.Files = append(req.Files, hostapi.ChangedFile{Path: rf.Path, Status: rf.Status, OldPath: rf.OldPath,
			LinesAdded: rf.Added, LinesRemoved: rf.Removed, Binary: rf.Binary, Flags: rf.Flags})
	}
	return req.Fit(hostapi.MaxChangesBody)
}

func postChanges(ctx context.Context, api reviewAPI, run string, req hostapi.ChangesReq, patch []byte,
	backoff time.Duration, log *slog.Logger) error {
	err := retryPost(ctx, backoff, log, func(ctx context.Context) error {
		_, err := api.Changes(ctx, run, req)
		return err
	})
	if err != nil || len(patch) == 0 {
		return err
	}
	return retryPost(ctx, backoff, log, func(ctx context.Context) error { return api.PutPatch(ctx, run, patch) })
}

func (s *Supervisor) reconcileChanges(ctx context.Context, rec hoststate.Run, cfg hoststate.Config, log *slog.Logger) {
	if rec.Base == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileChangesTimeout)
	defer cancel()

	var local string
	for _, f := range cfg.Folders {
		if f.Path == rec.Cwd {
			local = f.Rules
		}
	}
	rules, rulesErr := loadRules(ctx, rec.Base, local)

	objects := checkStore(ctx, rec.Base, log)
	f := computeFacts(ctx, rec.Base, rules)
	f.objects = objects
	req := changesReq(rec.Base, f, review.Signals(f.input(rules, rulesErr)), rec.WorkLog, rec.Worktree != "")
	req.Git = s.copyGit(ctx, rec, log)
	var patch []byte
	if rec.WorkLog == review.ModeFull {
		patch = f.patch.Bytes
	}
	if err := postChanges(ctx, s.opts.API, rec.Run, req, patch, s.run.Backoff, log); err != nil {
		log.Warn("could not post the changes of a run that did not end", "err", err)
	}
}

func (r *runner) review(ctx context.Context, stop acp.StopReason) (string, []hostapi.TaskMessage, error) {
	mode := r.start.Agent.WorkLog
	// a live process could plant a removed git file again between the check and the read
	frozen := r.freeze()
	r.checkGit(ctx)
	first := computeFacts(ctx, r.rec.Base, r.rules)

	pass := mode != review.ModeOff && (r.newFiles(first) || first.unavailable != "" ||
		r.opts.Gateway.Outputs(r.start.Run) > 0 || len(r.remarks()) > 0)
	var agent *report.Agent
	if pass {
		r.thaw()
		var msgs []hostapi.TaskMessage
		var err error
		if agent, msgs, err = r.reportPass(first); err != nil || len(msgs) > 0 {
			return "", msgs, err
		}
		frozen = r.freeze()
		r.checkGit(ctx)
	}

	second := r.endFacts(ctx)
	if msgs := r.takeQueued(); len(msgs) > 0 {
		r.thaw()
		r.log.Info("a message came while the changes were read; it goes first")
		return "", msgs, nil
	}
	if !frozen && second.unavailable == "" {
		second.unavailable = textNotFrozen
	}
	r.unchanged = second.unchanged()
	r.keepReviewed(second)
	// the posts below may retry for a long time, and the review already holds what it read
	r.thaw()
	if pass && !r.uncontained && second.unavailable != textUnread && moved(first, second) {
		r.events.error(fmt.Sprintf(errorMoved, r.rt.Spec.Name))
	}

	signals := review.Signals(r.reviewInput(second, agent))
	if err := r.postReview(ctx, second, signals, agent, pass, stop); err != nil {
		return "", nil, err
	}
	state, err := r.postState(ctx, hostapi.RunStateReq{State: stateFinished, Usage: r.events.lastUsage(),
		Answer: r.reply})
	return state, nil, err
}

func (r *runner) reportPass(f facts) (*report.Agent, []hostapi.TaskMessage, error) {
	r.opts.Gateway.Block(r.start.Run)
	defer r.opts.Gateway.Unblock(r.start.Run)
	r.requests.setDeny(true)
	defer r.requests.setDeny(false)

	r.events.status(statusReport)
	pctx, cancel := context.WithTimeout(r.agentCtx, r.opts.ReportTimeout)
	defer cancel()

	text := reportPrompt(reportInput{files: f.files, base: r.baseText(), unavailable: f.unavailable,
		signals: review.Signals(r.reviewInput(f, nil)), flows: r.rules.Flows, remarks: r.remarks()})
	for try := 1; try <= 2; try++ {
		reply, err := r.quietTurn(pctx, text)
		if r.stopping.Load() {
			return nil, nil, errStopped
		}
		if msgs := r.takeQueued(); len(msgs) > 0 {
			r.log.Info("a message came while the report was written; it goes first")
			return nil, msgs, nil
		}
		if err != nil {
			if errors.Is(pctx.Err(), context.DeadlineExceeded) && !r.cancelTurn(time.After(cancelWait)) {
				r.agentCancel()
			}
			r.log.Info("the report pass failed", "err", logErr(err))
			return nil, nil, nil
		}

		a, err := report.Extract(reply)
		if err == nil {
			cleaned, dropped := report.Clean(a)
			if len(dropped) > 0 {
				r.log.Info("dropped invalid parts of the report", "count", len(dropped))
			}
			return &cleaned, nil, nil
		}

		problems := []string{err.Error()}
		if re := (*report.Error)(nil); errors.As(err, &re) {
			problems = re.Problems
		}
		r.log.Info("the report reply is not valid", "try", try, "problems", len(problems))
		text = repairPrompt(problems)
	}
	return nil, nil, nil
}

func (r *runner) quietTurn(ctx context.Context, text string) (string, error) {
	reason, err := r.prompt(ctx, text, true)
	if err != nil {
		return "", err
	}
	if reason != acp.StopEndTurn && reason != acp.StopMaxTokens && reason != acp.StopMaxTurnRequests {
		return "", fmt.Errorf("the turn ended with %.40q", reason)
	}
	return r.events.replyText(), nil
}

func (r *runner) remarks() []hostapi.Remark {
	if r.start.Returned == nil {
		return nil
	}
	return r.start.Returned.Remarks
}

func (r *runner) baseText() string {
	b := r.rec.Base
	if b == nil || b.Git == nil {
		return textStartFolder
	}
	sha, uncommitted := strings.CutSuffix(b.Git.Revision, "+uncommitted")
	switch {
	case sha == "" || sha == "uncommitted":
		return textStartFolder
	case uncommitted:
		return sha[:min(len(sha), shortSHA)] + " and the uncommitted changes the folder had"
	}
	return sha[:min(len(sha), shortSHA)]
}

func (r *runner) reviewInput(f facts, agent *report.Agent) review.Input {
	in := f.input(r.rules, r.rulesErr)
	in.Allowed = r.requests.allowedTitles()
	in.GitChanges = slices.Clone(r.gitChanges)
	in.Blocked = r.blockedHosts()
	if agent == nil {
		return in
	}

	for _, c := range agent.Checks {
		in.Checks = append(in.Checks, review.Check{Name: c.Name, Command: c.Command, Result: c.Result})
	}
	for _, sg := range agent.Signals {
		in.Agent = append(in.Agent, review.Signal{Kind: sg.Kind, Detail: sg.Detail, Paths: sg.Paths})
	}
	return in
}

func moved(a, b facts) bool {
	if a.set != nil && b.set != nil {
		return a.set.State != b.set.State
	}
	return !slices.EqualFunc(a.files, b.files, sameFile)
}

func sameFile(a, b review.File) bool {
	return a.Path == b.Path && a.Status == b.Status && a.Added == b.Added && a.Removed == b.Removed && a.Binary == b.Binary
}

func (r *runner) postReview(ctx context.Context, f facts, signals []review.Signal, agent *report.Agent, made bool,
	stop acp.StopReason) error {
	mode := r.start.Agent.WorkLog
	run := r.start.Run

	req := changesReq(r.rec.Base, f, signals, mode, r.rec.Worktree != "")
	req.Git = r.copyGit(ctx)
	err := r.postChangesReq(ctx, req)
	if errors.Is(err, hostapi.ErrRejected) {
		r.log.Warn("Desklet refused the changes", "err", err)
		signals = append(signals, review.Signal{Kind: review.KindChangesUnavailable, Level: review.LevelDeep,
			Detail: "Could not compare the changes: " + textRefused})
		f = facts{unavailable: textRefused}
		err = r.postChangesReq(ctx, changesReq(r.rec.Base, f, signals, mode, r.rec.Worktree != ""))
	}
	switch {
	case errors.Is(err, hostapi.ErrRunEnded):
		return errEnded
	case errors.Is(err, hostapi.ErrRejected):
		r.log.Warn("Desklet refused the signals", "err", err)
	case err != nil:
		return err
	}

	if mode == review.ModeFull && len(f.patch.Bytes) > 0 {
		err := retryPost(ctx, r.opts.Backoff, r.log, func(ctx context.Context) error {
			return r.opts.API.PutPatch(ctx, run, f.patch.Bytes)
		})
		switch {
		// a 409 is also a repeat of another size; the report post right after tells an ended run
		case errors.Is(err, hostapi.ErrRunEnded), errors.Is(err, hostapi.ErrRejected):
			r.log.Warn("Desklet refused the patch", "err", err)
		case err != nil:
			return err
		}
	}

	if !made || mode == review.ModeOff {
		return nil
	}
	return r.postReport(ctx, f, signals, agent, stop)
}

func (r *runner) copyGit(ctx context.Context) *hostapi.RunGit {
	if r.rec.Worktree == "" || !r.folder.Git {
		return nil
	}

	w, _, err := r.opts.Dir.LoadWorktree(r.start.Task.ID)
	if err != nil {
		r.log.Warn("could not read the copy's record", "err", err)
	}
	return copyGit(ctx, r.opts.Git, r.folder.Path, w.BaseBranch, r.log)
}

func (s *Supervisor) copyGit(ctx context.Context, rec hoststate.Run, log *slog.Logger) *hostapi.RunGit {
	if rec.Worktree == "" {
		return nil
	}

	w, ok, err := s.opts.Dir.LoadWorktree(rec.Task)
	if err != nil || !ok {
		return nil
	}
	return copyGit(ctx, s.opts.Git, w.Folder, w.BaseBranch, log)
}

func (r *runner) postChangesReq(ctx context.Context, req hostapi.ChangesReq) error {
	return retryPost(ctx, r.opts.Backoff, r.log, func(ctx context.Context) error {
		_, err := r.opts.API.Changes(ctx, r.start.Run, req)
		return err
	})
}

func (r *runner) postReport(ctx context.Context, f facts, signals []review.Signal, agent *report.Agent,
	stop acp.StopReason) error {
	rf := report.Facts{Title: r.start.Task.Title, Instruction: r.start.Task.Instruction,
		Attention: review.Attention(signals)}
	for _, file := range f.files {
		rf.Files = append(rf.Files, report.File{Path: file.Path, Status: file.Status, Added: file.Added,
			Removed: file.Removed, Flags: file.Flags})
	}
	for _, sg := range review.ForMode(signals, r.start.Agent.WorkLog) {
		rf.Signals = append(rf.Signals, report.Signal{Kind: sg.Kind, Level: sg.Level, Detail: sg.Detail, Paths: sg.Paths})
	}
	for _, m := range r.remarks() {
		rf.Remarks = append(rf.Remarks, m.ID)
	}

	fallback := report.Fallback(rf, r.lastMessage, string(stop))
	rep := fallback
	if agent != nil {
		rep = report.Merge(*agent, rf)
	}

	for {
		body, err := json.Marshal(report.Fit(rep, report.MaxBytes, report.MaxFiles))
		if err != nil {
			return fmt.Errorf("encode the report: %w", err)
		}
		err = retryPost(ctx, r.opts.Backoff, r.log, func(ctx context.Context) error {
			_, err := r.opts.API.Report(ctx, r.start.Run, body)
			return err
		})
		switch {
		case errors.Is(err, hostapi.ErrRunEnded):
			return errEnded
		case errors.Is(err, hostapi.ErrRejected) && agent != nil:
			r.log.Warn("Desklet refused the report; posting the fallback", "err", err)
			rep, agent = fallback, nil
			continue
		case errors.Is(err, hostapi.ErrRejected):
			r.log.Warn("Desklet refused the report", "err", err)
			return nil
		}
		return err
	}
}

func (r *runner) failedChanges(ctx context.Context, frozen bool, resume func()) {
	if r.rec.Base == nil {
		resume()
		return
	}

	r.checkGit(ctx)
	f := r.endFacts(ctx)
	resume()
	if !r.prompted {
		r.unchanged = f.unchanged()
		return
	}
	if !frozen && f.unavailable == "" {
		f.unavailable = textNotFrozen
	}
	r.unchanged = f.unchanged()
	req := changesReq(r.rec.Base, f, review.Signals(r.reviewInput(f, nil)), r.start.Agent.WorkLog,
		r.rec.Worktree != "")
	req.Git = r.copyGit(ctx)
	var patch []byte
	if r.start.Agent.WorkLog == review.ModeFull {
		patch = f.patch.Bytes
	}
	if err := postChanges(ctx, r.opts.API, r.start.Run, req, patch, r.opts.Backoff, r.log); err != nil {
		r.log.Warn("could not post the changes of a failed run", "err", err)
	}
}

func (r *runner) endFacts(ctx context.Context) facts {
	uncontained := r.uncontained
	read := func(ctx context.Context) facts { return r.readEnd(ctx, uncontained) }
	return readWithin(ctx, r.opts.FrozenRead, read, func() {
		r.log.Warn("reading the changes took too long; resuming the agent", "limit", r.opts.FrozenRead)
		if r.proc == nil {
			return
		}
		if err := r.proc.Thaw(); err != nil {
			r.log.Warn("could not thaw the agent", "err", err)
		}
	})
}

// a paused file system server the agent started can block the reads for good, and only resuming it frees them
func readWithin(ctx context.Context, limit time.Duration, read func(context.Context) facts, resume func()) facts {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	out := make(chan facts, 1)
	go func() { out <- read(ctx) }()

	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case f := <-out:
		return f
	case <-timer.C:
		resume()
		return facts{unavailable: textUnread}
	}
}

// a process the run could not stop may still change the files, so they are not read for the review
func (r *runner) readEnd(ctx context.Context, uncontained bool) facts {
	objects := checkStore(ctx, r.rec.Base, r.log)
	if uncontained {
		return facts{unavailable: textNotFrozen, objects: objects}
	}

	f := computeFacts(ctx, r.rec.Base, r.rules)
	f.objects = objects
	return f
}

func (r *runner) freeze() bool {
	if r.proc == nil {
		return true
	}
	members, err := r.proc.Freeze()
	if len(members) > 0 {
		r.rec.Frozen = members
		r.save()
	}
	if err != nil {
		r.log.Warn("could not freeze the agent", "err", err)
		if errors.Is(err, proc.ErrUncontained) {
			r.markUncontained()
		}
		return false
	}
	return true
}

func (r *runner) markUncontained() {
	if r.uncontained {
		return
	}
	r.uncontained = true
	r.rec.Leftover = true
	r.save()
	if r.rec.Worktree == "" {
		r.events.error(errorUncontained)
		return
	}

	r.events.error(errorUncontained + " " + errorCannotApply)
	task := r.start.Task.ID
	w, ok, err := r.opts.Dir.LoadWorktree(task)
	if err != nil || !ok {
		r.log.Warn("could not read the copy's record", "err", err)
		return
	}
	w.Reviewed, w.Tampered, w.LeftoverBoot = "", false, r.rec.Boot
	if err := r.opts.Dir.SaveWorktree(task, w); err != nil {
		r.log.Warn("could not save the copy's record", "err", err)
	}
}

func (r *runner) thaw() {
	if r.proc == nil {
		return
	}
	if err := r.proc.Thaw(); err != nil {
		r.log.Warn("could not thaw the agent", "err", err)
	}
	if len(r.rec.Frozen) > 0 {
		r.rec.Frozen = nil
		r.save()
	}
}
