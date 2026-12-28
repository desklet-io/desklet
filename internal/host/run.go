package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/review"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	stateStarting = "starting"
	stateRunning  = "running"
	stateWaiting  = "waiting"
	stateFinished = "finished"
	stateFailed   = "failed"
	stateGone     = "gone"

	defaultStartTimeout = 2 * time.Minute
	defaultTurnIdle     = 30 * time.Minute
	defaultMaxRun       = 24 * time.Hour
	defaultBackoff      = time.Second
	defaultSettingsWait = 30 * time.Second
	settingsPoll        = 200 * time.Millisecond
	stopGrace           = 5 * time.Second
	exitWait            = 5 * time.Second
	maxRunLog           = 10 << 20
	maxErrorText        = 500
	maxStateError       = 2000
	maxWorktreeText     = 300
	maxAnswers          = 16
	maxLimitMessage     = 400
)

const (
	textWorktree     = "Could not set up a place to work without touching the folder: %s."
	textOwnFolder    = "Could not make the ~/Desklet folder again."
	textOldGit       = "Desklet needs git %d.%d or newer to run agents in a git folder."
	textPRHead       = "Could not get the latest commits of pull request #%d from its remote."
	textFromHead     = "Started from the last commit: your uncommitted files could not be brought along."
	textStartTimeout = "%s did not start within 2 minutes."
	textProtocol     = "%s speaks ACP version %d; this Desklet supports version %d."
	textNoHTTP       = "%s cannot connect to Desklet (no HTTP MCP support)."
	textLogin        = "Sign in to %s: run `desklet host login %s` in a terminal on %s."
	textKeyRefused   = "%s's model key was refused. Store a new one: run `desklet host login %s --key` in a terminal on %s."
	textRefusal      = "%s declined the task."
	textCancelled    = "%s stopped the turn."
	textError        = "%s reported an error: %s."
	logAgentError    = "%s reported an error"
	textExit         = "%s stopped unexpectedly (exit code %d). See `desklet host logs --run %s`."
	textSpawn        = "%s could not start: %s."
	textTurnIdle     = "%s stopped responding for 30 minutes."
	textRunTooLong   = "The run took longer than 24 hours."
	textCrashed      = "Desklet ran into an error on the computer and stopped the agent."
	textBadSession   = "%s answered with a session id Desklet cannot use."
	textBadRun       = "Desklet sent a run id this computer cannot use."
	textUsage        = "%s is out of usage."
	textEmptyAccount = "%s's model key has no credits left: protected runs need %s. Add credits at %s, then retry."
	textNotIncluded  = "Your ChatGPT plan does not include %s. Use a plan that does, or pay with an API key: " +
		"store one with `desklet host login %s --key` in a terminal on %s and choose API key in the agent's settings."
	logUsage       = "%s reached its usage limit"
	kindUsageLimit = "usage_limit"

	statusStarted   = "Started %s %s in %s"
	statusCopy      = "Working aside: %s stays as it is until you put the changes in"
	statusResumed   = "Resumed the previous session"
	statusNewSess   = "Started a new session; the previous one could not be resumed"
	statusWaiting   = "Waiting for a reply"
	statusAsks      = "%s asks before each step on %s"
	errorMaxOutput  = "%s ended the turn at its token limit."
	errorMaxRequest = "%s ended the turn at its limit of requests per turn."
)

var (
	errEnded   = errors.New("the run has ended on Desklet")
	errStopped = errors.New("the run is being stopped")
)

type runAPI interface {
	RunState(ctx context.Context, run string, req hostapi.RunStateReq) (string, error)
	Events(ctx context.Context, run string, events []hostapi.Event) (hostapi.EventsResult, error)
	Request(ctx context.Context, run string, req hostapi.RequestReq) (hostapi.RequestResult, error)
	Withdraw(ctx context.Context, run, ref string) (hostapi.RequestResult, error)
	Copy(ctx context.Context, run string, req hostapi.CopyReq) (string, error)
	DeliveryStep(ctx context.Context, delivery string, req hostapi.StepReq) (string, error)
	SourceDeleted(ctx context.Context, delivery string, req hostapi.SourceDeleteReq) (string, error)
	CreateMergeSet(ctx context.Context, req hostapi.MergeSetReq) (string, error)
	PutMergeFile(ctx context.Context, set string, n int, side string, data []byte) error
	CompleteMergeSet(ctx context.Context, set string) error
	MergeResolution(ctx context.Context, set string) ([]hostapi.MergeTake, error)
	MergeResult(ctx context.Context, set string, n int) ([]byte, error)
	reviewAPI
}

type runGateway interface {
	Add(run string, model *gateway.Model) (gateway.URLs, error)
	Outputs(run string) int
	Block(run string)
	Unblock(run string)
	AddUnix(run, path string, model *gateway.Model) (gateway.URLs, error)
	Remove(run string)
	Limited(run string) (time.Time, bool)
	NoCredits(run string) bool
	NotIncluded(run string) bool
	SignInRefused(run string) bool
}

type runOpts struct {
	API            runAPI
	Gateway        runGateway
	Dir            *hoststate.Dir
	Exe            string
	Env            []string
	Wrap           func(*exec.Cmd, sandbox.Policy) error
	Leader         bool
	Worktrees      *folders.Worktrees
	Git            *gitops.Git
	Refs           *hostRefs
	Log            *slog.Logger
	Version        string
	StartTimeout   time.Duration
	Backoff        time.Duration
	TurnIdle       time.Duration
	MaxRunDuration time.Duration
	ReportTimeout  time.Duration
	AskTimeout     time.Duration
	FrozenRead     time.Duration
	SettingsWait   time.Duration
	Working        func()
	Released       func(run string)
	Evaluation     func() Evaluation
	RestartStep    func(step string)
}

type runFolder struct {
	Path   string
	Label  string
	Git    bool
	Copies bool
	Own    bool
	Rules  string
}

type failure struct {
	text    string
	log     string
	kind    string
	resetAt time.Time
}

func (f *failure) Error() string {
	return f.text
}

func (f *failure) stateReq() hostapi.RunStateReq {
	req := hostapi.RunStateReq{State: stateFailed, Error: f.text, ErrorKind: f.kind}
	if !f.resetAt.IsZero() {
		req.LimitResetAt = &f.resetAt
	}
	return req
}

func failf(format string, args ...any) error {
	text := fmt.Sprintf(format, args...)
	return &failure{text: text, log: text}
}

func agentFail(text, logged string) error {
	return &failure{text: text, log: logged}
}

func logErr(err error) string {
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) {
		return fmt.Sprintf("acp error %d", rpcErr.Code)
	}
	return err.Error()
}

type runner struct {
	opts      runOpts
	start     hostapi.Start
	ask       *hostapi.Ask
	after     <-chan struct{}
	folder    runFolder
	rt        runtimes.Detected
	computer  string
	protected bool
	isOffer   bool
	sbx       *sandboxRun
	next      *hoststate.Protection
	rec       hoststate.Run
	events    *events
	requests  *requests
	rules     review.Rules
	rulesErr  error
	log       *slog.Logger

	agentCtx    context.Context
	agentCancel context.CancelFunc
	conn        *acp.Conn
	proc        *proc.Process
	runLog      *os.File
	tmp         string
	exited      chan struct{}
	exitCode    int
	spawned     int
	sessionID   string
	canClose    bool
	resumeVia   string
	resumed     bool
	way         runtimes.Payment
	merge       *hoststate.CopyMerge
	prompted    bool
	lastMessage string
	reply       string
	gitChanges  []string
	branchTip   string
	unchanged   bool
	madeCopy    bool
	linked      []string
	uncontained bool
	replaying   atomic.Bool
	stopping    atomic.Bool
	stopped     atomic.Bool
	waiting     atomic.Bool
	deadline    atomic.Bool
	inTurn      atomic.Bool
	active      atomic.Int64
	state       atomic.Value
	ending      atomic.Pointer[chan struct{}]

	mu         sync.Mutex
	stopText   string
	grace      time.Duration
	keepRecord bool
	sess       acp.Session
	mode       string
	queue      []hostapi.TaskMessage
	blocked    []string
	home       string
	taskHome   hoststate.HomeKey
	seen       map[string]bool
	wake       chan struct{}
	answers    chan hostapi.Answer
	done       chan struct{}
}

func newRunner(opts runOpts, start hostapi.Start, folder runFolder, rt runtimes.Detected, rec hoststate.Run) *runner {
	if opts.StartTimeout == 0 {
		opts.StartTimeout = defaultStartTimeout
	}
	if opts.Backoff == 0 {
		opts.Backoff = defaultBackoff
	}
	if opts.TurnIdle == 0 {
		opts.TurnIdle = defaultTurnIdle
	}
	if opts.MaxRunDuration == 0 {
		opts.MaxRunDuration = defaultMaxRun
	}
	if opts.SettingsWait == 0 {
		opts.SettingsWait = defaultSettingsWait
	}
	if opts.ReportTimeout == 0 {
		opts.ReportTimeout = defaultReportTimeout
	}
	if opts.AskTimeout == 0 {
		opts.AskTimeout = defaultAskTimeout
	}
	if opts.FrozenRead == 0 {
		opts.FrozenRead = defaultFrozenRead
	}

	log := opts.Log.With("run", start.Run)
	r := &runner{
		opts:    opts,
		start:   start,
		folder:  folder,
		rt:      rt,
		rec:     rec,
		events:  newEvents(opts.API, start.Run, start.Agent.WorkLog, opts.Backoff, log),
		log:     log,
		grace:   stopGrace,
		seen:    map[string]bool{},
		wake:    make(chan struct{}, 1),
		answers: make(chan hostapi.Answer, maxAnswers),
		done:    make(chan struct{}),
	}
	r.events.gone = r.gone
	r.requests = newRequests(opts.API, start.Run, rt.Spec.Name, r.events, opts.Backoff, log, r.gone)
	r.agentCtx, r.agentCancel = context.WithCancel(context.Background())
	return r
}

func (r *runner) run(ctx context.Context) {
	defer close(r.done)
	defer r.cleanup()

	unlink := context.AfterFunc(ctx, r.agentCancel)
	defer unlink()
	defer r.agentCancel()

	ectx, stopEvents := context.WithCancel(ctx)
	defer stopEvents()
	go r.events.loop(ectx)
	go r.watch()
	go r.answerLoop()

	defer func() {
		if v := recover(); v != nil {
			r.crashed(ctx, v, debug.Stack())
		}
	}()

	var err error
	if r.ask != nil {
		err = r.askRun(ctx)
	} else if err = r.begin(ctx); err == nil {
		err = r.turns(ctx)
	}
	r.end(ctx, err)
}

func (r *runner) crashed(ctx context.Context, v any, stack []byte) {
	r.log.Error("the run crashed", "panic", v, "stack", string(stack))
	r.requests.stop()
	r.shutdown(ctx)
	if _, err := r.postState(ctx, hostapi.RunStateReq{State: stateFailed, Error: textCrashed}); err != nil {
		r.log.Warn("could not report the crash", "err", err)
		r.keep()
	}
}

func (r *runner) message(msgs ...hostapi.TaskMessage) {
	r.mu.Lock()
	for _, m := range msgs {
		if r.seen[m.ID] {
			continue
		}
		r.seen[m.ID] = true
		r.queue = append(r.queue, m)
	}
	r.mu.Unlock()

	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *runner) SessionUpdate(_ string, u acp.Update) {
	r.touch()
	if r.replaying.Load() {
		return
	}
	r.events.update(u)
}

func (r *runner) RequestPermission(ctx context.Context, p acp.RequestPermissionParams) (acp.PermissionOutcome, error) {
	return r.requests.permission(ctx, p), nil
}

func (r *runner) answerLoop() {
	for {
		select {
		case a := <-r.answers:
			r.answer(a)
		case <-r.done:
			return
		}
	}
}

func (r *runner) answer(a hostapi.Answer) {
	if a.Answer.StopAsking {
		a.Answer.StopAsking = r.requests.allows(a) && r.stopAsking()
	}
	r.requests.answer(a)
}

func (r *runner) stopAsking() bool {
	spec := r.rt.Spec
	if !r.protected || r.ask != nil || spec.ProtectedModeFixed || len(spec.ProtectedModes) == 0 {
		return false
	}

	r.mu.Lock()
	sess := r.sess
	r.mu.Unlock()

	mode := spec.ProtectedModes[0]
	ctx, cancel := context.WithTimeout(r.agentCtx, r.opts.StartTimeout)
	defer cancel()

	var err error
	if spec.PolicyRefuses != nil && spec.PolicyRefuses(ctx, mode) {
		err = errors.New("the managed policy disables it")
	} else {
		err = r.setMode(ctx, sess, mode)
	}
	if err != nil {
		r.log.Info("could not stop asking, the run asks before each step", "mode", mode, "err", logErr(err))
		r.events.status(fmt.Sprintf(statusAsks, r.start.Agent.Name, r.computer))
		return false
	}

	r.mu.Lock()
	r.mode = mode
	r.mu.Unlock()
	return true
}

func (r *runner) gone() {
	r.stopping.Store(true)
	r.agentCancel()
}

func (r *runner) touch() {
	r.active.Store(time.Now().UnixNano())
}

func (r *runner) watch() {
	tick := time.NewTicker(max(min(r.opts.TurnIdle/4, time.Second), time.Millisecond))
	defer tick.Stop()
	limit := time.NewTimer(r.opts.MaxRunDuration)
	defer limit.Stop()

	r.touch()
	for {
		select {
		case <-r.agentCtx.Done():
			return
		case <-limit.C:
			r.deadline.Store(true)
			go r.stop(textRunTooLong, cancelWait, stopGrace)
			return
		case <-tick.C:
		}

		if !r.inTurn.Load() || r.requests.busy() || r.events.toolsOpen() {
			r.touch()
			continue
		}
		if time.Since(time.Unix(0, r.active.Load())) > r.opts.TurnIdle {
			r.deadline.Store(true)
			go r.stop(fmt.Sprintf(textTurnIdle, r.rt.Spec.Name), cancelWait, stopGrace)
			return
		}
	}
}

// stop ends the run; a non-empty text is posted as its failure once the agent is stopped
func (r *runner) stop(text string, turnWait, grace time.Duration) {
	r.markStopping(text, grace)

	r.requests.stop()
	deadline := time.After(turnWait)
	if !r.inTurn.Load() || !r.cancelTurn(deadline) {
		r.agentCancel()
	}

	select {
	case <-r.done:
	case <-deadline:
		r.agentCancel()
	}
}

// the cancel goes through the agent's stdin, which blocks for good when the agent stops reading it
func (r *runner) cancelTurn(deadline <-chan time.Time) bool {
	conn, session := r.agent()
	sent := make(chan struct{})
	go func() {
		_ = conn.Cancel(session)
		close(sent)
	}()

	select {
	case <-sent:
		return true
	case <-deadline:
		r.log.Warn("the agent did not take the cancel in time; stopping it")
		return false
	}
}

func (r *runner) setWaiting(waiting bool) {
	r.waiting.Store(waiting)
	r.rec.Waiting = waiting
	r.save()
	if r.opts.Working != nil {
		r.opts.Working()
	}
}

func (r *runner) markStopping(text string, grace time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.stopping.Load() {
		r.stopText, r.grace = text, grace
		r.stopping.Store(true)
	}
}

func (r *runner) begin(ctx context.Context) error {
	if err := r.post(ctx, hostapi.RunStateReq{State: stateRunning}); err != nil {
		return err
	}
	if !r.waitAfter(0) || r.stopping.Load() {
		return errStopped
	}

	if err := r.makeOwnFolder(); err != nil {
		return err
	}

	// older git ignores GIT_ATTR_SOURCE and would read the .gitattributes the agent writes
	if r.folder.Git {
		if v, err := r.opts.Git.Version(ctx); err != nil || !gitops.Supported(v) {
			return failf(textOldGit, gitops.MinMajor, gitops.MinMinor)
		}
	}

	cwd := r.folder.Path
	var made *folders.Base
	if r.folder.Copies {
		from, at, err := r.startFrom(ctx)
		if err != nil {
			return err
		}
		cp, err := r.opts.Worktrees.WorktreeAt(ctx, r.folder.Path, r.start.Task.ID, r.start.Task.Title, from, at)
		if errors.Is(err, folders.ErrNoBranch) {
			return failf(textNoSourceBranch, from, r.folder.Label)
		}
		if err != nil {
			return failf(textWorktree, clip(err.Error(), maxWorktreeText))
		}
		if cp.Base == nil {
			cp = withRecordedBranch(r.opts.Dir, r.start.Task.ID, cp)
		}
		cwd, made = cp.Path, cp.Base
		r.rec.Worktree, r.rec.Branch = cp.Path, cp.Branch
		if cp.FromHead {
			r.events.error(textFromHead)
		}
		keep := ""
		if r.start.Merge != nil {
			keep = r.start.Run
		}
		if err := restoreCopy(ctx, r.opts.Git, r.opts.Dir, r.opts.Refs, r.start.Task.ID, keep); err != nil {
			return err
		}
		if r.start.Merge != nil {
			if err := r.prepareMerge(ctx, cp); err != nil {
				return err
			}
		}
		r.noteBranchTip(ctx, made)
	}
	if r.stopping.Load() {
		return errStopped
	}
	r.rec.Cwd = cwd
	r.events.setRoot(cwd)

	r.takeBase(ctx, cwd, made)
	if r.stopping.Load() {
		return errStopped
	}

	url, err := r.startAgent(ctx, cwd)
	if err != nil {
		return err
	}

	sctx, cancel := context.WithTimeout(r.agentCtx, r.opts.StartTimeout)
	defer cancel()
	if err := r.initialize(sctx); err != nil {
		return err
	}
	r.events.status(fmt.Sprintf(statusStarted, r.rt.Spec.Name, r.rt.Version, r.folder.Label))
	if r.rec.Branch != "" {
		r.events.status(fmt.Sprintf(statusCopy, r.folder.Label))
	}
	r.baseStatus()

	sess, err := r.session(sctx, cwd, url)
	if err != nil {
		return err
	}
	if err := r.applyOptions(sctx, sess); err != nil {
		return err
	}
	r.mu.Lock()
	r.sess = sess
	r.mu.Unlock()

	r.rec.SessionID = r.sessionID
	r.save()
	r.recordHomeSession()
	req := hostapi.RunStateReq{State: stateRunning, RuntimeSessionID: r.sessionID, Branch: r.rec.Branch}
	if r.start.Resume != nil {
		req.Resumed = &r.resumed
	}
	return r.post(ctx, req)
}

func (r *runner) makeOwnFolder() error {
	if !r.folder.Own {
		return nil
	}
	if err := os.Mkdir(r.folder.Path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		r.log.Warn("could not make the computer's own folder", "err", err)
		return failf(textOwnFolder)
	}
	return nil
}

// startFrom answers the branch a copy starts from and, for a pull request follow-up, the head fetched from its remote
func (r *runner) startFrom(ctx context.Context) (from, at string, err error) {
	pr := r.start.PullRequest
	if pr == nil {
		from = r.start.Task.StartBranch
		if from != "" && r.opts.Git.ValidBranch(ctx, from) != nil {
			return "", "", failf(textBadBranch, from)
		}
		return from, "", nil
	}

	if r.opts.Git.ValidBranch(ctx, pr.Target) != nil {
		return "", "", failf(textBadBranch, pr.Target)
	}
	dst, err := r.opts.Git.PushDestination(ctx, r.folder.Path, pr.Target)
	if err != nil {
		return "", "", failf(textPRHead, pr.Number)
	}
	at, err = r.opts.Git.FetchBranch(ctx, r.folder.Path, dst)
	if err != nil {
		r.log.Warn("could not fetch the pull request's branch", "err", err)
		return "", "", failf(textPRHead, pr.Number)
	}
	return pr.Target, at, nil
}

func (r *runner) firstText() string {
	text := firstPrompt(r.start, r.resumed)
	if r.resumed {
		text += "\n\n" + cwdPrompt(r.rec.Cwd)
	}
	if r.folder.Own {
		text += "\n\n" + promptOwnFolder
	}
	if block := r.copyPrompt(); block != "" {
		text += "\n\n" + block
	}
	if r.sbx != nil {
		text += "\n\n" + environmentPrompt(r.sbx.network, r.sbx.hidden)
	}
	return text
}

func (r *runner) turns(ctx context.Context) error {
	text := r.firstText()
	for {
		r.prompted = true
		reason, err := r.prompt(r.agentCtx, text, false)
		r.lastMessage = clip(r.events.lastMessage(), maxLastMessage)
		r.reply = answerText(r.events.lastMessage())
		r.checkGit(ctx)
		if err != nil {
			return r.agentFailure(r.agentCtx, err)
		}
		if reason != acp.StopCancelled && !r.stopping.Load() {
			if f := r.gatewayFailure(); f != nil {
				return f
			}
			if f := r.usageFailure(r.lastMessage, maxLimitMessage, true); f != nil {
				return f
			}
		}

		switch reason {
		case acp.StopRefusal:
			return failf(textRefusal, r.rt.Spec.Name)
		case acp.StopCancelled:
			if r.stopping.Load() {
				return errStopped
			}
			return failf(textCancelled, r.rt.Spec.Name)
		case acp.StopMaxTokens:
			r.events.error(fmt.Sprintf(errorMaxOutput, r.rt.Spec.Name))
		case acp.StopMaxTurnRequests:
			r.events.error(fmt.Sprintf(errorMaxRequest, r.rt.Spec.Name))
		}
		if r.stopping.Load() {
			return errStopped
		}

		r.events.flush(ctx)
		if msgs := r.takeQueued(); len(msgs) > 0 {
			if text, err = r.replyText(ctx, msgs); err != nil {
				return err
			}
			continue
		}

		state, err := r.postState(ctx, hostapi.RunStateReq{State: stateRunning})
		switch {
		case err != nil:
			return err
		case terminal(state):
			return errEnded
		case state != stateWaiting || r.requests.withdrawnPending():
			var msgs []hostapi.TaskMessage
			if state, msgs, err = r.review(ctx, reason); err != nil {
				return err
			}
			if len(msgs) > 0 {
				if text, err = r.replyText(ctx, msgs); err != nil {
					return err
				}
				continue
			}
			if terminal(state) {
				return nil
			}
		}

		r.events.status(statusWaiting)
		r.events.flush(ctx)
		msgs, err := r.waitMessages(ctx)
		if err != nil {
			return err
		}
		if text, err = r.replyText(ctx, msgs); err != nil {
			return err
		}
	}
}

func (r *runner) prompt(ctx context.Context, text string, quiet bool) (acp.StopReason, error) {
	r.events.startTurn(quiet)
	r.touch()
	r.inTurn.Store(true)
	reason, err := r.conn.Prompt(ctx, r.sessionID, text)
	r.inTurn.Store(false)
	r.events.endTurn()
	return reason, err
}

func (r *runner) takeQueued() []hostapi.TaskMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	msgs := r.queue
	r.queue = nil
	return msgs
}

func (r *runner) waitMessages(ctx context.Context) ([]hostapi.TaskMessage, error) {
	r.setWaiting(true)
	defer r.setWaiting(false)

	for {
		if msgs := r.takeQueued(); len(msgs) > 0 {
			return msgs, nil
		}

		select {
		case <-r.wake:
		case <-r.agentCtx.Done():
			if ctx.Err() != nil || r.stopping.Load() {
				return nil, errStopped
			}
			return nil, r.exitFailure()
		}
	}
}

func (r *runner) end(ctx context.Context, err error) {
	r.requests.stop()

	r.mu.Lock()
	stopText := r.stopText
	r.mu.Unlock()

	var f *failure
	isFailure := errors.As(err, &f)
	switch {
	case err == nil:
		r.closeAndShutdown(ctx)
	case stopText != "":
		r.log.Info("run stopped", "reason", stopText)
		stopped := r.shutdown(ctx)
		if r.deadline.Load() {
			r.failedChanges(ctx, stopped, func() {})
		} else {
			checkStore(ctx, r.rec.Base, r.log)
		}
		if _, perr := r.postState(ctx, hostapi.RunStateReq{State: stateFailed, Error: stopText}); perr != nil {
			r.log.Warn("could not report the stop", "err", perr)
			r.keep()
		}
	case isFailure && !r.stopping.Load():
		r.log.Info("run failed", "reason", f.log)
		r.failedChanges(ctx, r.freeze(), r.thaw)
		if _, perr := r.postState(ctx, f.stateReq()); perr != nil {
			r.log.Warn("could not report the failure", "err", perr)
			r.keep()
		}
		r.shutdown(ctx)
	default:
		if !errors.Is(err, errEnded) && !errors.Is(err, errStopped) {
			r.log.Warn("run ended", "err", err)
			if !isFailure {
				r.keep()
			}
		}
		r.shutdown(ctx)
		if ctx.Err() == nil {
			checkStore(ctx, r.rec.Base, r.log)
		}
	}
}

// keep leaves the run record for the next Reconcile, which reports the run Desklet never heard the end of
func (r *runner) keep() {
	r.mu.Lock()
	r.keepRecord = true
	r.mu.Unlock()
}

func (r *runner) closeAndShutdown(ctx context.Context) {
	if r.proc != nil && r.canClose && r.sessionID != "" {
		r.stopping.Store(true)
		cctx, cancel := context.WithTimeout(r.agentCtx, stopGrace)
		if err := r.conn.CloseSession(cctx, r.sessionID); err != nil {
			r.log.Debug("could not close the session", "err", err)
		}
		cancel()
	}
	r.shutdown(ctx)
}

func (r *runner) shutdown(ctx context.Context) bool {
	if r.proc == nil {
		r.stopped.Store(true)
		return true
	}
	r.stopping.Store(true)

	r.mu.Lock()
	grace := r.grace
	r.mu.Unlock()

	stopped := true
	if err := r.proc.Stop(grace); err != nil {
		r.log.WarnContext(ctx, "could not stop the agent", "err", err)
		stopped = false
		if errors.Is(err, proc.ErrUncontained) {
			r.markUncontained()
			r.events.flush(ctx)
		}
	}
	_ = r.conn.Close()
	select {
	case <-r.exited:
	case <-time.After(exitWait):
		r.log.WarnContext(ctx, "the agent did not exit")
		stopped = false
	}

	r.stopped.Store(stopped)

	if r.sbx != nil {
		r.checkGit(ctx)
		r.events.flush(ctx)
	}
	return stopped
}

func (r *runner) cleanup() {
	r.opts.Gateway.Remove(r.start.Run)
	r.closeSandbox()

	r.mu.Lock()
	home := r.taskHome
	r.mu.Unlock()
	released := true
	if home.Task != "" && r.stopped.Load() && !r.uncontained {
		if err := r.opts.Dir.ReleaseHome(home, r.start.Run); err != nil {
			r.log.Warn("could not mark the program home free", "err", err)
			released = false
		}
	}

	// leftover processes may still work in it, and a removal racing them can wedge the file system
	switch {
	case r.tmp != "" && r.uncontained:
		if err := r.opts.Dir.KeepRunTemp(r.start.Run, r.rec.Boot); err != nil {
			r.log.Warn("could not mark the temp folder for removal after a restart", "err", err)
		}
	case r.tmp != "":
		if err := os.RemoveAll(r.tmp); err != nil {
			r.log.Warn("could not remove the temp folder", "err", err)
		}
	}
	if r.runLog != nil {
		_ = r.runLog.Close()
	}
	r.mu.Lock()
	keep := r.keepRecord
	r.mu.Unlock()
	if r.isOffer {
		return
	}

	r.rec.Process = ""
	if keep {
		r.save()
		r.handOver()
		return
	}
	if r.uncontained || !r.stopped.Load() || !released {
		r.rec.ReapOnly, r.rec.Leftover = true, r.uncontained
		r.save()
		r.handOver()
		return
	}
	if err := r.opts.Dir.DeleteRun(r.start.Run); err != nil {
		r.log.Warn("could not remove the run record", "err", err)
		r.rec.ReapOnly = true
		r.save()
		r.handOver()
	}
}

func (r *runner) handOver() {
	if r.opts.Released != nil {
		r.opts.Released(r.start.Run)
	}
}

func (r *runner) save() {
	if err := r.opts.Dir.SaveRun(r.rec); err != nil {
		r.log.Warn("could not save the run record", "err", err)
	}
}

func (r *runner) post(ctx context.Context, req hostapi.RunStateReq) error {
	state, err := r.postState(ctx, req)
	if err != nil {
		return err
	}
	if terminal(state) {
		return errEnded
	}
	return nil
}

func (r *runner) postState(ctx context.Context, req hostapi.RunStateReq) (string, error) {
	r.events.flush(ctx)
	if req.State == stateFailed && req.ErrorKind != kindInterrupted {
		r.rec.Failed = &req
		r.save()
	}
	if terminal(req.State) {
		posted := make(chan struct{})
		r.ending.Store(&posted)
		defer func() {
			r.ending.Store(nil)
			close(posted)
		}()
	}

	state, err := postRunState(ctx, r.opts.API, r.start.Run, req, r.opts.Backoff, r.log)
	if err == nil && state != "" {
		r.state.Store(state)
	}
	return state, err
}

func (r *runner) lastState() string {
	if s, ok := r.state.Load().(string); ok {
		return s
	}
	return stateStarting
}

func postRunState(ctx context.Context, api runAPI, run string, req hostapi.RunStateReq, backoff time.Duration,
	log *slog.Logger) (string, error) {
	req.Error = reportText(req.Error, maxStateError)
	var state string
	err := retryPost(ctx, backoff, log, func(ctx context.Context) error {
		var err error
		state, err = api.RunState(ctx, run, req)
		return err
	})

	var ae *hostapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return stateGone, nil
	}
	return state, err
}

func terminal(state string) bool {
	return state != stateStarting && state != stateRunning && state != stateWaiting
}

func reportText(s string, n int) string {
	home, _ := os.UserHomeDir()
	return clip(homeText(home, s), n)
}

func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
