package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	defaultMaxRuns = 2
	cancelWait     = 10 * time.Second
	haltWait       = 3 * time.Second
	haltGrace      = 2 * time.Second
	stopAllBudget  = 10 * time.Second
	roleOwner      = "owner"
	homeKeep       = 30 * 24 * time.Hour
	defaultHomeMax = 10 << 30

	textNotOwner = "This agent is not protected on %s, so it takes tasks only from its owner."
	textNoSwitch = "Agents on %s are not protected (%s). Fix it with `desklet host doctor`, " +
		"or run `desklet host allow-unprotected` there."
	textFullNotOwner = "This agent can change any file on %s, so it takes tasks only from its owner."
	textNoFullAccess = "Full access is not allowed on %s yet. Run `desklet host allow-full-access` there."
	textSharedFolder = "Agents that change only their folder have worked in %s. They could leave settings there " +
		"that this agent runs without asking, so give it a folder of its own."
	textNoKey = "Store a model key for %s: run `desklet host login %s --key` in a terminal on %s."
	textNoWay = "Sign in to %s: run `desklet host login %s` in a terminal on %s. " +
		"Or store an API key: run `desklet host login %s --key` there."
	textSignInAgain = "Sign in to %s again: run `desklet host login %s` in a terminal on %s."
	textNoPayment   = "%s on %s cannot pay with %q."
	textNoFolder    = "This agent's folder is no longer on %s."
	textNotReady    = "%s is not ready on %s: %s."
	textUnknownRT   = "Desklet does not know this program"
	textBusy        = "%s is already running %d %s."
	textRestart     = "The computer restarted while the agent was working."

	kindInterrupted = "interrupted"
	textNoRecord    = "Could not save the run on the computer: %v."
	logAwakeNotMac  = "--keep-awake works on macOS only"
)

var errUnknownFolder = errors.New("the folder is not on this computer")

type SupervisorOpts struct {
	API            runAPI
	Gateway        runGateway
	Dir            *hoststate.Dir
	Exe            string
	Env            []string
	Home           string
	Wrap           func(*exec.Cmd, sandbox.Policy) error
	Leader         bool
	Worktrees      *folders.Worktrees
	Git            *gitops.Git
	Forge          forge.Forge
	Log            *slog.Logger
	Version        string
	MaxRuns        int
	KeepAwake      bool
	Awake          func() (stop func(), err error)
	Rereport       func(ctx context.Context) error
	Stale          func()
	CheckBranches  func()
	ServerHas      func(feature string) bool
	Changed        func()
	StartTimeout   time.Duration
	Backoff        time.Duration
	TurnIdle       time.Duration
	MaxRunDuration time.Duration
	AskTimeout     time.Duration
	HomeMax        int64
	StopBudget     time.Duration
	Process        string
	Released       func(origin *Supervisor, run string)

	copies *copyLocks
}

type Supervisor struct {
	opts SupervisorOpts
	run  runOpts
	log  *slog.Logger
	sync *syncStore

	base   context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	hostID    string
	name      string
	folders   map[string]hoststate.Folder
	runtimes  []runtimes.Detected
	eval      Evaluation
	active    map[string]*runner
	asking    map[string]int
	pending   map[string]pendingAsk
	askTail   chan struct{}
	copies    *copyLocks
	records   sync.Mutex
	closed    bool
	runs      sync.WaitGroup
	awakeStop func()
	pruning   bool
	pruneMore bool
	reconcile sync.Mutex
}

func NewSupervisor(opts SupervisorOpts) *Supervisor {
	if opts.MaxRuns == 0 {
		opts.MaxRuns = defaultMaxRuns
	}
	opts.HomeMax = cmp.Or(opts.HomeMax, defaultHomeMax)
	opts.StopBudget = cmp.Or(opts.StopBudget, stopAllBudget)
	if opts.Home == "" {
		opts.Home, _ = os.UserHomeDir()
	}
	if opts.KeepAwake && opts.Awake == nil {
		if awakeSupported {
			opts.Awake = startAwake
		} else {
			opts.Log.Info(logAwakeNotMac)
		}
	}
	if !opts.KeepAwake {
		opts.Awake = nil
	}
	if opts.Wrap == nil {
		opts.Wrap = sandbox.Wrap
		opts.Leader = runtime.GOOS == "darwin"
	}
	if opts.Git == nil {
		var lock func(string) func()
		if opts.Worktrees != nil {
			lock = opts.Worktrees.Lock
		}
		opts.Git = gitops.New(gitops.Opts{Lock: lock})
	}
	if opts.Forge == nil {
		opts.Forge = forge.NewGitHub(forge.GitHubOpts{})
	}
	if opts.copies == nil {
		opts.copies = newCopyLocks()
	}

	base, cancel := context.WithCancel(context.Background())
	s := &Supervisor{
		opts: opts,
		run: runOpts{
			API: opts.API, Gateway: opts.Gateway, Dir: opts.Dir, Worktrees: opts.Worktrees, Git: opts.Git,
			Refs: newHostRefs(), Log: opts.Log,
			Exe: opts.Exe, Env: opts.Env, Wrap: opts.Wrap, Leader: opts.Leader,
			Version: opts.Version, StartTimeout: opts.StartTimeout, Backoff: cmp.Or(opts.Backoff, defaultBackoff),
			TurnIdle: opts.TurnIdle, MaxRunDuration: opts.MaxRunDuration, AskTimeout: opts.AskTimeout,
			ServerHas: opts.ServerHas,
		},
		log:     opts.Log,
		sync:    &syncStore{dir: opts.Dir},
		base:    base,
		cancel:  cancel,
		folders: map[string]hoststate.Folder{},
		active:  map[string]*runner{},
		asking:  map[string]int{},
		pending: map[string]pendingAsk{},
		copies:  opts.copies,
	}
	s.run.Working = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.awake()
	}
	s.run.Evaluation = func() Evaluation {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.eval
	}
	if opts.Released != nil {
		s.run.Released = func(run string) { opts.Released(s, run) }
	}
	return s
}

func (s *Supervisor) SetReport(hostID, name string, byID map[string]hoststate.Folder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostID, s.name, s.folders = hostID, name, byID
}

func (s *Supervisor) SetRuntimes(rts []runtimes.Detected) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runtimes = rts
}

func (s *Supervisor) SetProtection(e Evaluation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.eval = e
}

func (s *Supervisor) Start(ctx context.Context, seq int64, st hostapi.Start) {
	if s.seen(st.Run) {
		s.log.Debug("ignored a repeated start", "run", st.Run)
		return
	}
	if !hoststate.ValidID(st.Run) {
		s.refuseBadRun(hoststate.Run{Run: st.Run, HostID: s.hostID, StartSeq: seq, Task: st.Task.ID, Agent: st.Agent.ID})
		return
	}

	c := s.check(ctx, st)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ctx.Err() != nil {
		return
	}

	rec := hoststate.Run{Run: st.Run, HostID: s.hostID, StartSeq: seq, Task: st.Task.ID, Agent: st.Agent.ID,
		Folder: st.Agent.Folder, Cwd: c.folder.Path, DeskOnly: st.Agent.DeskOnly, Runtime: c.rt.Spec.ID,
		WorkLog: st.Agent.WorkLog, StartedAt: time.Now().UTC(), Process: s.opts.Process}
	if refusal := s.admit(rec, c.refusal, s.busy()+len(s.pending)); refusal != "" {
		s.refuse(rec, refusal)
		return
	}

	r := newRunner(s.run, st, runFolderOf(c.folder), c.rt, rec)
	r.protected, r.way, r.computer = c.protected, c.way, s.name
	session := ""
	if st.Resume != nil {
		session = st.Resume.Session
	}
	r.after = waitAll(append(s.freeing(), s.askOn(session, s.copies.held(st.Task.ID)), s.pendingOn(session),
		s.onTask(st.Task.ID, st.Agent.ID))...)
	s.launch(r)
}

type pendingAsk struct {
	session string
	done    chan struct{}
}

func (s *Supervisor) known(run string) bool {
	_, pending := s.pending[run]
	return s.closed || pending || s.active[run] != nil
}

func (s *Supervisor) seen(run string) bool {
	s.mu.Lock()
	known := s.known(run)
	s.mu.Unlock()
	return known || s.sync.isEnded(run)
}

func (s *Supervisor) admit(rec hoststate.Run, refusal string, busy int) string {
	if refusal == "" && busy >= s.opts.MaxRuns {
		noun := "tasks"
		if busy == 1 {
			noun = "task"
		}
		refusal = fmt.Sprintf(textBusy, s.name, busy, noun)
	}
	if refusal == "" {
		if err := s.opts.Dir.SaveRun(rec); err != nil {
			refusal = fmt.Sprintf(textNoRecord, err)
		}
	}
	return refusal
}

func runFolderOf(f hoststate.Folder) runFolder {
	return runFolder{Path: f.Path, Label: f.Label, Git: f.Git, Copies: f.Copies(), Rules: f.Rules}
}

func (s *Supervisor) Ask(ctx context.Context, seq int64, a hostapi.Ask) {
	if s.seen(a.Run) {
		s.log.Debug("ignored a repeated ask", "run", a.Run)
		return
	}
	if !hoststate.ValidID(a.Run) {
		s.refuseBadRun(hoststate.Run{Run: a.Run, HostID: s.hostID, StartSeq: seq, Task: a.Task.ID, Agent: a.Agent.ID})
		return
	}

	c := s.check(ctx, askStart(a))

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known(a.Run) {
		return
	}
	p := pendingAsk{session: a.Resume.Session, done: make(chan struct{})}
	s.pending[a.Run] = p
	prev, turn := s.askTail, make(chan struct{})
	s.askTail = turn

	s.runs.Go(guarded(s.log, "a question", func() {
		launched := false
		defer func() {
			s.mu.Lock()
			delete(s.pending, a.Run)
			if s.askTail == turn {
				s.askTail = nil
			}
			s.mu.Unlock()
			if !launched {
				close(p.done)
			}
			close(turn)
		}()
		launched = s.ask(ctx, seq, a, askChecked{admission: c, prev: prev, done: p.done})
	}))
}

type askChecked struct {
	admission
	prev <-chan struct{}
	done chan struct{}
}

func (s *Supervisor) ask(ctx context.Context, seq int64, a hostapi.Ask, c askChecked) (launched bool) {
	folder, refusal := c.folder, c.refusal
	var cp folders.Copy
	var made bool
	s.claimTask(a.Task.ID)
	if refusal == "" && folder.Copies() {
		cp, made, refusal = s.askCopy(ctx, folder, a)
	}

	// questions launch in the order they came, so one on a session never waits for a later one
	if c.prev != nil {
		<-c.prev
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, a.Run)
	s.asking[a.Task.ID]--
	if s.asking[a.Task.ID] == 0 {
		delete(s.asking, a.Task.ID)
	}
	if s.closed || ctx.Err() != nil {
		return false
	}

	var after <-chan struct{}
	if w := s.workRun(a.Task.ID); w != nil && refusal == "" {
		if w.stopping.Load() || terminal(w.lastState()) {
			after = w.done
		} else {
			refusal = textStillWorking
		}
	}
	if refusal == "" && after == nil {
		after = s.askOn(a.Resume.Session, nil)
	}
	if refusal == "" {
		after = waitAll(after, s.onTask(a.Task.ID, a.Agent.ID))
	}

	rec := hoststate.Run{Run: a.Run, HostID: s.hostID, StartSeq: seq, Task: a.Task.ID, Agent: a.Agent.ID,
		Folder: a.Agent.Folder, Cwd: folder.Path, DeskOnly: a.Agent.DeskOnly, Runtime: c.rt.Spec.ID, WorkLog: a.Agent.WorkLog,
		Worktree: cp.Path, Branch: cp.Branch, StartedAt: time.Now().UTC(), Process: s.opts.Process}
	if refusal = s.admit(rec, refusal, s.busy()); refusal != "" {
		s.refuse(rec, refusal)
		if made {
			s.runs.Go(guarded(s.log, "a copy removal", func() { s.dropCopy(a.Task.ID, folder.Path, cp) }))
		}
		return false
	}

	r := newAskRunner(s.run, a, runFolderOf(folder), c.rt, rec)
	r.protected, r.way, r.after, r.madeCopy, r.done = c.protected, c.way, waitAll(append(s.freeing(), after)...), made, c.done
	s.launch(r)
	return true
}

func (s *Supervisor) claimTask(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := s.copies.held(task); ch != nil; ch = s.copies.held(task) {
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
	}
	s.asking[task]++
}

func (s *Supervisor) taskInUse(task string) bool {
	if s.asking[task] > 0 {
		return true
	}
	for _, a := range s.active {
		if a.rec.Task == task {
			return true
		}
	}
	return false
}

func (s *Supervisor) askCopy(ctx context.Context, folder hoststate.Folder, a hostapi.Ask) (
	cp folders.Copy, made bool, refusal string) {
	from := a.Task.StartBranch
	cp, ok, err := folders.Existing(ctx, folder.Path, a.Task.ID)
	if err == nil && !ok {
		// a copy removed because it changed nothing leaves no record and comes back as it was
		if _, kept, lerr := s.opts.Dir.LoadWorktree(a.Task.ID); lerr == nil && !kept {
			if from != "" && s.opts.Git.ValidBranch(ctx, from) != nil {
				return folders.Copy{}, false, fmt.Sprintf(textBadBranch, from)
			}
			cp, err = s.opts.Worktrees.Worktree(ctx, folder.Path, a.Task.ID, a.Task.Title, from)
			if errors.Is(err, folders.ErrNoBranch) {
				return folders.Copy{}, false, fmt.Sprintf(textNoSourceBranch, from, folder.Label)
			}
			ok, made = err == nil, err == nil
		}
	}
	if made && cp.Base != nil {
		if err := s.opts.Dir.SaveWorktree(a.Task.ID, newWorktree(folder.Path, cp)); err != nil {
			s.log.Warn("could not save the copy's record", "task", a.Task.ID, "err", err)
		}
	}
	if err != nil || !ok {
		s.log.Info("the task's copy is gone", "run", a.Run, "err", err)
		return folders.Copy{}, false, fmt.Sprintf(textCopyGone, s.hostName())
	}
	return withRecordedBranch(s.opts.Dir, a.Task.ID, cp), made, ""
}

func (s *Supervisor) askOn(session string, copying <-chan struct{}) <-chan struct{} {
	var waits []<-chan struct{}
	if copying != nil {
		waits = append(waits, copying)
	}
	for _, a := range s.active {
		if session != "" && a.ask != nil && a.ask.Resume.Session == session {
			waits = append(waits, a.done)
		}
	}
	return waitAll(waits...)
}

// runs of one task and agent share a program home, which holds one run at a time
func (s *Supervisor) onTask(task, agent string) <-chan struct{} {
	var waits []<-chan struct{}
	for _, r := range s.active {
		if r.rec.Task == task && r.rec.Agent == agent {
			waits = append(waits, r.done)
		}
	}
	return waitAll(waits...)
}

func (s *Supervisor) pendingOn(session string) <-chan struct{} {
	var waits []<-chan struct{}
	for _, p := range s.pending {
		if session != "" && p.session == session {
			waits = append(waits, p.done)
		}
	}
	return waitAll(waits...)
}

func waitAll(waits ...<-chan struct{}) <-chan struct{} {
	waits = slices.DeleteFunc(waits, func(w <-chan struct{}) bool { return w == nil })
	switch len(waits) {
	case 0:
		return nil
	case 1:
		return waits[0]
	}

	all := make(chan struct{})
	go func() {
		for _, w := range waits {
			<-w
		}
		close(all)
	}()
	return all
}

func (s *Supervisor) workRun(task string) *runner {
	for _, r := range s.active {
		if r.ask == nil && r.rec.Task == task {
			return r
		}
	}
	return nil
}

func (s *Supervisor) hostName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.name
}

func (s *Supervisor) launch(r *runner) {
	run := r.start.Run
	s.active[run] = r
	s.awake()
	s.changed()
	s.runs.Go(guarded(s.log, "the program home prune", s.PruneHomes))
	s.runs.Go(func() {
		guarded(r.log, "the run", func() { r.run(s.base) })()
		s.mu.Lock()
		delete(s.active, run)
		s.removePlaceholders(r)
		if r.stopped.Load() && !r.uncontained {
			s.removeDeskFolder(r.rec)
		}
		s.endRun(run)
		s.awake()
		closed := s.closed
		s.mu.Unlock()
		s.dropUnchanged(r)
		s.changed()
		s.checkBranches()
		// a closed supervisor cannot see the runs of the current connection that have not picked a home yet
		if !closed {
			guarded(s.log, "the program home prune", s.PruneHomes)()
		}
	})
}

func (s *Supervisor) dropUnchanged(r *runner) {
	drop := r.unchanged
	if r.ask != nil {
		drop = r.madeCopy
	}
	if !drop || r.uncontained || r.rec.Worktree == "" {
		return
	}
	s.dropCopy(r.rec.Task, r.folder.Path, folders.Copy{Path: r.rec.Worktree, Branch: r.rec.Branch})
}

func (s *Supervisor) dropCopy(task, repo string, cp folders.Copy) {
	if w, _, err := s.opts.Dir.LoadWorktree(task); err != nil || proc.SameBoot(w.LeftoverBoot) {
		return
	}

	s.mu.Lock()
	if s.taskInUse(task) {
		s.mu.Unlock()
		return
	}
	release, ok := s.copies.take(task)
	s.mu.Unlock()
	if !ok {
		return
	}
	defer release()

	busy := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.taskInUse(task)
	}
	removed, err := s.opts.Worktrees.Remove(s.base, repo, cp, busy)
	if err != nil {
		s.log.Warn("could not remove an unchanged copy", "task", task, "err", err)
		return
	}
	if !removed {
		return
	}
	if err := s.opts.Dir.DeleteWorktree(task); err != nil {
		s.log.Warn("could not remove the copy's record", "task", task, "err", err)
	}
}

func (s *Supervisor) Runs() []hoststate.StatusRun {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]hoststate.StatusRun, 0, len(s.active))
	for _, r := range s.active {
		out = append(out, hoststate.StatusRun{Run: r.start.Run, Task: r.rec.Task, Folder: r.folder.Label,
			Runtime: r.rec.Runtime, State: r.lastState(), StartedAt: r.rec.StartedAt})
	}
	return out
}

func (s *Supervisor) changed() {
	if s.opts.Changed != nil {
		go s.opts.Changed()
	}
}

func (s *Supervisor) checkBranches() {
	if s.opts.CheckBranches != nil {
		s.opts.CheckBranches()
	}
}

type admission struct {
	folder    hoststate.Folder
	rt        runtimes.Detected
	protected bool
	way       runtimes.Payment
	refusal   string
}

func (s *Supervisor) check(ctx context.Context, st hostapi.Start) admission {
	s.mu.Lock()
	name, eval := s.name, s.eval
	s.mu.Unlock()

	rt, known := s.detected(st.Agent.Runtime)
	full, err := runtimes.FullAccess(st.Agent.Options)
	if err != nil {
		return admission{rt: rt, refusal: fmt.Sprintf(textOptions, err)}
	}

	protected := known && !full && eval.Protects(rt.Spec)
	if !ownerOnly(startAuthors(st)) && !protected {
		text := textNotOwner
		if full {
			text = textFullNotOwner
		}
		return admission{rt: rt, refusal: fmt.Sprintf(text, name)}
	}

	cfg, err := s.opts.Dir.LoadConfig()
	if err != nil {
		s.log.Warn("could not read the config", "err", err)
	}
	switch {
	case full && cfg.FullAccessAllowedAt == nil:
		return admission{rt: rt, refusal: fmt.Sprintf(textNoFullAccess, name)}
	case !full && !protected && cfg.UnprotectedAllowedAt == nil:
		return admission{rt: rt, refusal: fmt.Sprintf(textNoSwitch, name, eval.unprotectedReason(rt.Spec, known))}
	}

	opts, _ := rt.Spec.Options(st.Agent.Options, protected)
	var way runtimes.Payment
	if protected {
		ways := rt.Ways()
		var ok bool
		if way, ok = pickWay(ways, opts.Payment, s.offersModel(rt, opts.Model)); !ok {
			return admission{rt: rt, refusal: wayRefusal(rt.Spec, ways, opts.Payment, name)}
		}
	} else if opts.Payment != "" {
		s.log.Info("ignored the payment of an unprotected run", "run", st.Run, "payment", opts.Payment)
	}

	folder, refusal := s.startFolder(ctx, st, cfg, name)
	if refusal != "" {
		return admission{rt: rt, refusal: refusal}
	}

	switch {
	case !known:
		return admission{folder: folder, rt: rt, refusal: fmt.Sprintf(textNotReady, st.Agent.Runtime, name, textUnknownRT)}
	case !rt.Runnable():
		return admission{folder: folder, rt: rt, refusal: fmt.Sprintf(textNotReady, rt.Spec.Name, name, rt.Problem)}
	case !protected && !rt.SignedIn:
		return admission{folder: folder, rt: rt, refusal: fmt.Sprintf(textLogin, rt.Spec.Name, rt.Spec.ID, name)}
	}
	return admission{folder: folder, rt: rt, protected: protected, way: way}
}

// an explicit choice never falls back; the default is the first ready way that offers the agent's model
func pickWay(ways []runtimes.Way, chosen runtimes.Payment, offers func(runtimes.Payment) bool) (runtimes.Payment, bool) {
	if chosen != "" {
		i := slices.IndexFunc(ways, func(w runtimes.Way) bool { return w.Payment == chosen })
		return chosen, i >= 0 && ways[i].Ready
	}

	var first runtimes.Payment
	for _, w := range ways {
		if !w.Ready {
			continue
		}
		if offers(w.Payment) {
			return w.Payment, true
		}
		first = cmp.Or(first, w.Payment)
	}
	return first, first != ""
}

func wayRefusal(spec runtimes.Spec, ways []runtimes.Way, chosen runtimes.Payment, computer string) string {
	signIn := slices.IndexFunc(ways, func(w runtimes.Way) bool { return w.Payment == runtimes.PaymentChatGPT })
	hasKey := slices.ContainsFunc(ways, func(w runtimes.Way) bool { return w.Payment == runtimes.PaymentKey })

	switch {
	case chosen == runtimes.PaymentKey && hasKey || chosen == "" && signIn < 0:
		return fmt.Sprintf(textNoKey, spec.Name, spec.ID, computer)
	case chosen != "" && chosen != runtimes.PaymentChatGPT || signIn < 0:
		return fmt.Sprintf(textNoPayment, spec.Name, computer, chosen)
	case ways[signIn].Refused:
		return fmt.Sprintf(textSignInAgain, spec.Name, spec.ID, computer)
	case chosen == "" && hasKey:
		return fmt.Sprintf(textNoWay, spec.Name, spec.ID, computer, spec.ID)
	}
	return fmt.Sprintf(textLogin, spec.Name, spec.ID, computer)
}

func (s *Supervisor) offersModel(rt runtimes.Detected, model string) func(runtimes.Payment) bool {
	return func(p runtimes.Payment) bool {
		// a way whose models are not read yet is not ruled out
		if model == "" {
			return true
		}
		o, err := runtimes.LoadOffer(s.opts.Dir, rt.Spec.ID, p)
		if err != nil || o.Failed || o.At.IsZero() {
			return true
		}
		return slices.ContainsFunc(o.Models, func(m runtimes.Model) bool { return m.Value == model })
	}
}

func (s *Supervisor) startFolder(ctx context.Context, st hostapi.Start, cfg hoststate.Config, name string) (
	f hoststate.Folder, refusal string) {
	if st.Agent.DeskOnly {
		return s.deskFolder(st.Task.ID)
	}

	f, ok := s.folder(st.Agent.Folder, cfg)
	if !ok && s.opts.Rereport != nil {
		if err := s.opts.Rereport(ctx); err != nil {
			s.log.Warn("could not report the state again", "err", err)
		}
		f, ok = s.folder(st.Agent.Folder, cfg)
	}
	if !ok {
		return hoststate.Folder{}, fmt.Sprintf(textNoFolder, name)
	}
	return f, ""
}

func (s *Supervisor) folder(id string, cfg hoststate.Config) (hoststate.Folder, bool) {
	s.mu.Lock()
	f, ok := s.folders[id]
	s.mu.Unlock()
	if !ok {
		return hoststate.Folder{}, false
	}

	for _, c := range cfg.Folders {
		if c.Path == f.Path {
			return c, true
		}
	}
	return hoststate.Folder{}, false
}

func (s *Supervisor) detected(id string) (runtimes.Detected, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, d := range s.runtimes {
		if d.Spec.ID == id {
			return d, true
		}
	}
	return runtimes.Detected{}, false
}

func (s *Supervisor) busy() int {
	n := 0
	for _, r := range s.active {
		if !r.stopping.Load() {
			n++
		}
	}
	return n
}

// a stopping run keeps its processes until it ends, so a run started in its slot waits for it
func (s *Supervisor) freeing() []<-chan struct{} {
	var stopping []<-chan struct{}
	for _, r := range s.active {
		if r.stopping.Load() && !r.stopped.Load() {
			stopping = append(stopping, r.done)
		}
	}
	if s.busy()+len(stopping) < s.opts.MaxRuns {
		return nil
	}
	return stopping
}

func (s *Supervisor) refuseBadRun(rec hoststate.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.refuse(rec, textBadRun)
	}
}

func (s *Supervisor) refuse(rec hoststate.Run, text string) {
	s.log.Info("refused a run", "run", rec.Run, "reason", text)
	rec.Refusal, rec.Process = text, ""
	if err := s.opts.Dir.SaveRun(rec); err != nil {
		s.log.Warn("could not save the refused run", "run", rec.Run, "err", err)
	}
	s.endRun(rec.Run)

	s.runs.Go(guarded(s.log, "a refusal", func() {
		_, err := postRunState(s.base, s.opts.API, rec.Run, hostapi.RunStateReq{State: stateFailed, Error: text},
			s.run.Backoff, s.log)
		if err != nil {
			s.log.Warn("could not report a refused start", "run", rec.Run, "err", err)
			return
		}
		if err := s.opts.Dir.DeleteRun(rec.Run); err != nil {
			s.log.Warn("could not remove the run record", "run", rec.Run, "err", err)
		}
	}))
}

func (s *Supervisor) Cancel(run string) {
	s.mu.Lock()
	r := s.active[run]
	s.mu.Unlock()
	if r == nil {
		s.log.Info("cancel for a run that is not running", "run", run)
		return
	}

	s.log.Info("canceling a run", "run", run)
	r.markStopping("", stopGrace)
	go r.stop("", cancelWait, stopGrace)
}

func (s *Supervisor) Message(m hostapi.Message) (result, reason string) {
	s.mu.Lock()
	r := s.active[m.Run]
	s.mu.Unlock()
	if r == nil || r.stopping.Load() {
		s.log.Info("message for a run that is not running", "run", m.Run)
		return hostapi.AckDropped, reasonNotRunning
	}

	if m.Message.From.Role != roleOwner && !r.protected {
		s.log.Warn("refused a message from someone other than the owner to an unprotected run", "run", m.Run,
			"role", m.Message.From.Role)
		r.events.error(fmt.Sprintf(textUnprotectedMessage, m.Message.From.Name))
		return hostapi.AckDropped, reasonOwnerOnly
	}
	r.message(m.Message)
	return hostapi.AckApplied, ""
}

func (s *Supervisor) Answer(a hostapi.Answer) (result, reason string) {
	s.mu.Lock()
	r := s.active[a.Run]
	s.mu.Unlock()
	if r == nil {
		s.log.Info("answer for a run that is not running", "run", a.Run)
		return hostapi.AckDropped, reasonNotRunning
	}

	if a.From.Role != "" && a.From.Role != roleOwner {
		if !r.protected {
			s.log.Warn("refused an answer from someone other than the owner to an unprotected run", "run", a.Run,
				"role", a.From.Role)
			r.events.error(fmt.Sprintf(textUnprotectedAnswer, a.From.Name))
			return hostapi.AckDropped, reasonOwnerOnly
		}
		a.Answer.StopAsking = false
	}

	select {
	case r.answers <- a:
		return hostapi.AckApplied, ""
	default:
		s.log.Warn("dropped an answer, too many are waiting", "run", a.Run)
		return hostapi.AckDropped, reasonAnswersFull
	}
}

func (s *Supervisor) RemoveFolder(ctx context.Context, id string) {
	err := s.removeFolder(ctx, id)
	if err == nil {
		s.log.Info("removed a folder at Desklet's request", "folder", id)
		return
	}

	s.log.Warn("did not remove a folder at Desklet's request; reporting it again", "folder", id, "err", err)
	if s.opts.Stale != nil {
		s.opts.Stale()
	}
}

func (s *Supervisor) removeFolder(ctx context.Context, id string) error {
	s.mu.Lock()
	f, ok := s.folders[id]
	s.mu.Unlock()
	if !ok {
		return errUnknownFolder
	}

	_, err := s.opts.Dir.UpdateConfig(ctx, func(c *hoststate.Config) error {
		i := slices.IndexFunc(c.Folders, func(cf hoststate.Folder) bool { return cf.Path == f.Path })
		if i < 0 {
			return errUnknownFolder
		}
		if err := s.opts.Dir.FolderInUse(c.Folders[i]); err != nil {
			return err
		}
		c.Folders = slices.Delete(c.Folders, i, i+1)
		return nil
	})
	return err
}

func (s *Supervisor) Reconcile(ctx context.Context) error {
	s.reconcile.Lock()
	recs, err := s.opts.Dir.Runs()
	if err != nil {
		s.reconcile.Unlock()
		return err
	}
	cfg, err := s.opts.Dir.LoadConfig()
	if err != nil {
		s.log.Warn("could not read the config", "err", err)
	}

	for _, rec := range recs {
		if err := s.reconcileRun(ctx, rec, cfg); err != nil {
			s.reconcile.Unlock()
			return err
		}
	}
	s.reconcile.Unlock()

	if err := s.opts.Dir.RemoveKeptTemps(proc.SameBoot); err != nil {
		s.log.Warn("could not remove the temp folders kept after a run", "err", err)
	}
	if err := s.opts.Dir.RemoveLegacyHomes(); err != nil {
		s.log.Warn("could not remove the old program homes", "err", err)
	}
	s.runs.Go(guarded(s.log, "the program home prune", s.PruneHomes))

	if err := s.opts.Dir.PruneSnapshots(func(run string) bool { return s.isActive(run) }); err != nil {
		s.log.Warn("could not remove old snapshots", "err", err)
	}
	if err := s.opts.Dir.PruneBases(s.taskBusy); err != nil {
		s.log.Warn("could not remove the base stores of gone copies", "err", err)
	}
	s.reconcileCopies()
	s.reconcileDeliveries()
	return nil
}

func (s *Supervisor) reconcileRun(ctx context.Context, rec hoststate.Run, cfg hoststate.Config) error {
	log := s.log.With("run", rec.Run)
	if s.mayStillSpawn(rec) {
		log.Info("left the run to its earlier connection, which may still be starting it")
		return nil
	}

	var reapErr error
	if rec.PID > 0 || len(rec.Frozen) > 0 {
		var killed int
		killed, reapErr = proc.Reap(proc.Record{PID: rec.PID, PGID: rec.PGID, Start: rec.Start, Boot: rec.Boot,
			Frozen: rec.Frozen})
		if reapErr != nil {
			log.Warn("could not reap the agent", "err", reapErr)
		}
		if killed > 0 {
			log.Info("reaped a leftover agent", "processes", killed)
		}
	}

	if rec.Protected != nil {
		s.reconcileGit(*rec.Protected, reapErr == nil, log)
	}
	released := true
	// a leftover process may sit outside the group Reap sees, so its home waits for a restart
	if reapErr == nil && !rec.Leftover {
		released = s.releaseHome(rec, log)
	}
	if rec.ReapOnly {
		if reapErr == nil && released {
			s.dropRecord(rec, log)
		}
		return nil
	}

	req := hostapi.RunStateReq{State: stateFailed, Error: textRestart}
	switch {
	case rec.Refusal != "":
		req.Error = rec.Refusal
	case rec.Failed != nil:
		req = *rec.Failed
	case !rec.Waiting && reapErr == nil:
		req.ErrorKind = kindInterrupted
	}
	s.reconcileChanges(ctx, rec, cfg, log)
	if _, err := postRunState(ctx, s.opts.API, rec.Run, req, s.run.Backoff, log); err != nil {
		if ctx.Err() != nil || isDisconnect(err) || mustStop(err) {
			return err
		}
		log.Warn("Desklet refused the restart report", "err", err)
	}

	if reapErr != nil || !released {
		s.keepForReap(rec, log)
		return nil
	}
	s.dropRecord(rec, log)
	return nil
}

func (s *Supervisor) adoptRun(run string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.active[run] != nil {
		return
	}

	s.runs.Go(guarded(s.log, "an adopted run", func() {
		s.reconcile.Lock()
		defer s.reconcile.Unlock()

		recs, err := s.opts.Dir.Runs()
		if err != nil {
			s.log.Warn("could not read the run records", "err", err)
			return
		}
		i := slices.IndexFunc(recs, func(r hoststate.Run) bool { return r.Run == run })
		if i < 0 {
			return
		}
		cfg, err := s.opts.Dir.LoadConfig()
		if err != nil {
			s.log.Warn("could not read the config", "err", err)
		}
		if err := s.reconcileRun(s.base, recs[i], cfg); err != nil {
			s.log.Warn("could not report a run an earlier connection left", "run", run, "err", err)
		}
	}))
}

func (s *Supervisor) dropRecord(rec hoststate.Run, log *slog.Logger) {
	s.mu.Lock()
	s.endRun(rec.Run)
	s.removeDeskFolder(rec)
	s.mu.Unlock()
	if err := s.opts.Dir.DeleteRun(rec.Run); err != nil {
		log.Warn("could not remove the run record", "err", err)
	}
	if tmp, err := s.opts.Dir.RunTemp(rec.Run); err == nil {
		_ = os.RemoveAll(tmp)
	}
}

// a runner of an earlier connection in this process may still be starting its agent in the home
func (s *Supervisor) mayStillSpawn(rec hoststate.Run) bool {
	return rec.PID == 0 && len(rec.Frozen) == 0 && rec.Process != "" && rec.Process == s.opts.Process
}

func (s *Supervisor) releaseHome(rec hoststate.Run, log *slog.Logger) bool {
	if rec.Task == "" || rec.Runtime == "" {
		return true
	}

	ok := true
	for _, class := range []string{hoststate.HomeOwner, hoststate.HomeShared} {
		k := hoststate.HomeKey{Runtime: rec.Runtime, Agent: cmp.Or(rec.Agent, "none"), Task: rec.Task, Class: class}
		if err := s.opts.Dir.ReleaseHome(k, rec.Run); err != nil {
			log.Warn("could not mark the program home free", "err", err)
			ok = false
		}
	}
	return ok
}

func (s *Supervisor) keepForReap(rec hoststate.Run, log *slog.Logger) {
	s.mu.Lock()
	s.endRun(rec.Run)
	s.mu.Unlock()

	rec.ReapOnly = true
	if err := s.opts.Dir.SaveRun(rec); err != nil {
		log.Warn("could not save the run record", "err", err)
	}
}

// another run of the folder still has the placeholders mounted, and removing them would unmount them
func (s *Supervisor) removePlaceholders(r *runner) {
	if r.sbx == nil || r.sbx.redirect == nil || r.uncontained {
		return
	}
	for _, other := range s.active {
		if other.folder.Path == r.folder.Path {
			return
		}
	}
	if err := r.sbx.redirect.RemovePlaceholders(); err != nil {
		r.log.Warn("could not remove the git placeholders", "err", err)
	}
}

func (s *Supervisor) reconcileGit(w sandbox.GitWatch, reaped bool, log *slog.Logger) {
	check := sandbox.RestoreRedirectCheck(w)
	removed, kept, err := check.Check()
	if err != nil {
		log.Warn("could not remove the git redirect files", "err", err)
	}
	if len(removed) > 0 {
		log.Warn("removed git files that can redirect git", "files", removed)
	}
	if len(kept) > 0 {
		log.Warn("could not remove git files that can redirect git", "files", kept)
	}
	if !reaped {
		return
	}
	if err := check.RemovePlaceholders(); err != nil {
		log.Warn("could not remove the git placeholders", "err", err)
	}
}

func (s *Supervisor) PruneHomes() {
	s.mu.Lock()
	if s.pruning {
		s.pruneMore = true
		s.mu.Unlock()
		return
	}
	s.pruning = true
	s.mu.Unlock()

	done := false
	defer func() {
		if !done {
			s.mu.Lock()
			s.pruning, s.pruneMore = false, false
			s.mu.Unlock()
		}
	}()
	for {
		err := s.opts.Dir.PruneHomes(time.Now().Add(-homeKeep), s.opts.HomeMax, s.homeInUse, proc.SameBoot)
		if err != nil {
			s.log.Warn("could not clean up the program homes", "err", err)
		}

		s.mu.Lock()
		if !s.pruneMore {
			s.pruning, done = false, true
			s.mu.Unlock()
			return
		}
		s.pruneMore = false
		s.mu.Unlock()
	}
}

func (s *Supervisor) homeInUse(path string) bool {
	s.mu.Lock()
	runs := make([]*runner, 0, len(s.active))
	for _, r := range s.active {
		runs = append(runs, r)
	}
	s.mu.Unlock()

	for _, r := range runs {
		// a run that has not picked its home yet still refreshes it, so its task's home must stay
		if r.rec.Task != "" && filepath.Base(path) == r.rec.Task {
			return true
		}
		r.mu.Lock()
		home := r.home
		r.mu.Unlock()
		if home == path {
			return true
		}
	}
	return false
}

func (s *Supervisor) taskBusy(task string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taskInUse(task) || s.copies.held(task) != nil
}

func (s *Supervisor) isActive(run string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[run] != nil
}

func (s *Supervisor) StopAll(ctx context.Context, reason string) {
	s.mu.Lock()
	s.closed = true
	runs := make([]*runner, 0, len(s.active))
	for _, r := range s.active {
		runs = append(runs, r)
	}
	s.mu.Unlock()

	for _, r := range runs {
		go r.stop(reason, haltWait, haltGrace)
	}

	idle := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(idle)
	}()

	budget := time.NewTimer(s.opts.StopBudget)
	defer budget.Stop()
	select {
	case <-idle:
	case <-budget.C:
	case <-ctx.Done():
	}

	s.cancel()
	// an apply cut short here finishes at the next start, from its saved copy action
	select {
	case <-idle:
	case <-time.After(s.opts.StopBudget):
		runs, copies := s.ending()
		s.log.Warn("stopped waiting for runs that are still ending", "runs", runs, "copies", copies)
	}
}

func (s *Supervisor) ending() (runs, copies []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for run := range s.active {
		runs = append(runs, run)
	}
	slices.Sort(runs)
	return runs, s.copies.list()
}

func (s *Supervisor) endRun(run string) {
	if err := s.sync.end(run); err != nil {
		s.log.Warn("could not save the ended run", "run", run, "err", err)
	}
}

func (s *Supervisor) awake() {
	n := 0
	for _, r := range s.active {
		if !r.waiting.Load() {
			n++
		}
	}

	switch {
	case n > 0 && s.awakeStop == nil && s.opts.Awake != nil:
		stop, err := s.opts.Awake()
		if err != nil {
			s.log.Warn("could not keep the computer awake", "err", err)
			return
		}
		s.awakeStop = stop
	case n == 0 && s.awakeStop != nil:
		s.awakeStop()
		s.awakeStop = nil
	}
}

type syncStore struct {
	dir *hoststate.Dir

	mu sync.Mutex
}

func (st *syncStore) isEnded(run string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, err := st.dir.LoadSync()
	return err == nil && s.IsEnded(run)
}

func (st *syncStore) end(run string) error {
	_, err := st.update(func(s *hoststate.Sync) { s.End(run) })
	return err
}

func (st *syncStore) load() (hoststate.Sync, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.dir.LoadSync()
}

func (st *syncStore) update(fn func(*hoststate.Sync)) (hoststate.Sync, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, err := st.dir.LoadSync()
	if err != nil {
		return hoststate.Sync{}, err
	}
	fn(&s)
	return s, st.dir.SaveSync(s)
}
