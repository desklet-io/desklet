package host

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/httpx"
	"github.com/desklet-io/desklet/internal/oauth"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const (
	TextStop = "Desklet stopped on the computer while the agent was working."

	defaultSyncWait    = hostapi.MaxSyncWait * time.Second
	defaultSyncGap     = time.Second
	defaultConnPoll    = 5 * time.Second
	defaultConfigPoll  = 2 * time.Second
	defaultBranchPoll  = time.Minute
	RuntimePoll        = 10 * time.Minute
	defaultHeartbeat   = 10 * time.Second
	defaultUpdateRetry = 10 * time.Minute
	requestRate        = 25
	requestBurst       = 50
	lockTries          = 5
	runLogKeep         = 7 * 24 * time.Hour
	defaultTidy        = 24 * time.Hour
	lockRetry          = 50 * time.Millisecond
	quickCrashes       = 3
	crashWindow        = 5 * time.Minute
	defaultCrashWait   = time.Minute
)

var (
	errReconnect = errors.New("the connection changed")
	errUpdated   = errors.New("desklet was updated on this computer")
)

type Opts struct {
	Dir        *hoststate.Dir
	Log        *slog.Logger
	Version    string
	MaxRuns    int
	KeepAwake  bool
	Specs      []runtimes.Spec
	Env        []string
	HTTP       *http.Client
	Protection Evaluator
	Forge      forge.Forge
	ServiceExe string
	GOOS       string
	SetPath    func(string)

	SyncWait    time.Duration
	SyncGap     time.Duration
	ConnPoll    time.Duration
	ConfigPoll  time.Duration
	BranchPoll  time.Duration
	PRPoll      time.Duration
	RuntimePoll time.Duration
	Heartbeat   time.Duration
	Backoff     time.Duration
	UpdateRetry time.Duration
	Tidy        time.Duration
	CrashWait   time.Duration
}

type Host struct {
	opts         Opts
	log          *slog.Logger
	http         *http.Client
	limiter      *rate.Limiter
	sessionID    string
	process      string
	sessionStart time.Time

	statusMu sync.Mutex
	status   hoststate.Status
	stopped  bool
	sup      *Supervisor

	// an apply or a commit runs on after its session ends, so the next session must wait for it
	worktrees *folders.Worktrees
	copies    *copyLocks

	chatgpt map[string]*runtimes.ChatGPTSource

	pathDropped map[string]bool
	pathLogged  bool
}

func New(opts Opts) *Host {
	opts.MaxRuns = cmp.Or(opts.MaxRuns, defaultMaxRuns)
	opts.SyncWait = cmp.Or(opts.SyncWait, defaultSyncWait)
	opts.SyncGap = cmp.Or(opts.SyncGap, defaultSyncGap)
	opts.ConnPoll = cmp.Or(opts.ConnPoll, defaultConnPoll)
	opts.ConfigPoll = cmp.Or(opts.ConfigPoll, defaultConfigPoll)
	opts.BranchPoll = cmp.Or(opts.BranchPoll, defaultBranchPoll)
	opts.PRPoll = cmp.Or(opts.PRPoll, defaultPRPoll)
	opts.RuntimePoll = cmp.Or(opts.RuntimePoll, RuntimePoll)
	opts.Heartbeat = cmp.Or(opts.Heartbeat, defaultHeartbeat)
	opts.Backoff = cmp.Or(opts.Backoff, defaultBackoff)
	opts.UpdateRetry = cmp.Or(opts.UpdateRetry, defaultUpdateRetry)
	opts.Tidy = cmp.Or(opts.Tidy, defaultTidy)
	opts.CrashWait = cmp.Or(opts.CrashWait, defaultCrashWait)
	opts.GOOS = cmp.Or(opts.GOOS, runtime.GOOS)
	if opts.ServiceExe == "" {
		opts.ServiceExe, _ = os.Executable()
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.Specs == nil {
		opts.Specs = runtimes.Builtin()
	}
	if opts.Forge == nil {
		opts.Forge = forge.NewGitHub(forge.GitHubOpts{})
	}
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	if opts.Protection == nil {
		exe, _ := os.Executable()
		opts.Protection = NewProtection(ProtectionOpts{Dir: opts.Dir, Exe: exe, Log: opts.Log})
	}

	httpClient := opts.HTTP
	if httpClient == nil {
		httpClient = &http.Client{CheckRedirect: httpx.NoRedirect}
	}
	chatgpt := map[string]*runtimes.ChatGPTSource{}
	for _, s := range opts.Specs {
		if s.ChatGPT != nil {
			chatgpt[s.ID] = runtimes.NewChatGPTSource(runtimes.ChatGPTSourceOpts{
				Dir: opts.Dir, Runtime: s.ID, ChatGPT: s.ChatGPT, HTTP: &http.Client{CheckRedirect: httpx.NoRedirect},
			})
		}
	}
	return &Host{
		opts: opts, log: opts.Log, http: httpClient, limiter: rate.NewLimiter(requestRate, requestBurst),
		sessionID: hostapi.NewSession(), chatgpt: chatgpt, process: rand.Text(),
		worktrees: copyWorktrees(opts.Dir), copies: newCopyLocks(),
	}
}

func (h *Host) Run(ctx context.Context) error {
	unlock, err := h.opts.Dir.Lock()
	// a status or folder command holds the lock for a moment to see whether the host runs
	for i := 0; errors.Is(err, hoststate.ErrLocked) && i < lockTries && sleep(ctx, lockRetry); i++ {
		unlock, err = h.opts.Dir.Lock()
	}
	if err != nil {
		return err
	}
	defer unlock()

	h.newSession()

	if !h.backOff(ctx) {
		return nil
	}
	if err := h.serve(ctx); err != nil {
		return err
	}
	if err := h.opts.Dir.ClearStarts(); err != nil {
		h.log.Warn("could not clear the start times", "err", err)
	}
	return nil
}

func (h *Host) newSession() {
	start, err := h.opts.Dir.NextSessionStart(time.Now())
	if err != nil {
		h.log.Warn("could not read the last session start", "err", err)
	}
	h.sessionStart, h.sessionID = start, hostapi.NewSessionAt(start)
}

func (h *Host) acceptSession() {
	if err := h.opts.Dir.AcceptSessionStart(h.sessionStart); err != nil {
		h.log.Warn("could not record the session start", "err", err)
	}
}

// launchd and systemd restart a crashed host within seconds, so a crash on every start would loop
func (h *Host) backOff(ctx context.Context) bool {
	now := time.Now()
	starts, err := h.opts.Dir.RecordStart(now, now.Add(-crashWindow))
	if err != nil {
		h.log.Warn("could not record the start time", "err", err)
		return true
	}
	if starts <= quickCrashes {
		return true
	}

	h.log.Warn("desklet host stopped unexpectedly several times; waiting before it starts again",
		"stops", starts-1, "wait", h.opts.CrashWait)
	return sleep(ctx, h.opts.CrashWait)
}

func (h *Host) serve(ctx context.Context) error {
	defer func() {
		h.statusMu.Lock()
		h.stopped = true
		h.statusMu.Unlock()
	}()

	h.pruneRunLogs()

	now := time.Now().UTC()
	h.statusMu.Lock()
	h.stopped = false
	h.statusMu.Unlock()
	h.setStatus(func(s *hoststate.Status) {
		*s = hoststate.Status{PID: os.Getpid(), Version: h.opts.Version, StartedAt: now, State: hoststate.StateNotConnected,
			MaxRuns: h.opts.MaxRuns, KeepAwake: h.opts.KeepAwake, Runs: []hoststate.StatusRun{}}
	})

	exe, err := os.Stat(h.opts.ServiceExe)
	if err != nil {
		h.log.Warn("could not read the desklet binary; an update will not restart the host", "err", err)
	}
	hctx, stop := context.WithCancel(ctx)
	defer stop()
	go h.heartbeat(hctx)
	go h.tidy(hctx)

	h.log.Info("desklet host started", "version", h.opts.Version, "max_runs", h.opts.MaxRuns)
	for {
		h.applyPath()
		cred, gen, ok := h.waitCredential(ctx)
		if !ok {
			return nil
		}

		err := h.session(ctx, cred, gen)
		var update *hostapi.UpdateRequiredError
		switch {
		case ctx.Err() != nil:
			h.log.Info("desklet host stopped")
			return nil
		case errors.Is(err, errDisconnected):
			h.log.Warn("connect this computer again: run `desklet host connect`")
			h.setStatus(func(s *hoststate.Status) { s.State, s.Host = hoststate.StateConnectAgain, nil })
			if !h.waitGeneration(ctx, gen) {
				return nil
			}
		case errors.Is(err, hostapi.ErrReplaced):
			h.log.Warn("stopped the runs: another computer is signed in as this one. On the one that shouldn't be, " +
				"run `desklet host reset-identity`, then restart the host on the one that should.")
			h.setStatus(func(s *hoststate.Status) { s.State = hoststate.StateReplaced })
			if !h.waitReset(ctx, gen) {
				return nil
			}
		case errors.As(err, &update):
			h.setUpdateRequired(update, gen)
			// a running exe is locked on Windows, so scoop and winget could not replace it
			if h.opts.GOOS == "windows" {
				return nil
			}
			if err := h.waitUpdate(ctx, exe, gen); err != nil {
				return err
			}
		case err != nil && !errors.Is(err, errReconnect):
			h.log.Warn("the connection to Desklet ended", "err", err)
			if !sleep(ctx, h.opts.Backoff) {
				return nil
			}
		}
	}
}

func (h *Host) setUpdateRequired(e *hostapi.UpdateRequiredError, gen string) {
	u := hoststate.Update{Version: h.opts.Version, Minimum: e.Minimum, Generation: gen}
	h.statusMu.Lock()
	known := h.status.UpdateRequired != nil && *h.status.UpdateRequired == u
	h.statusMu.Unlock()

	if !known {
		h.log.Warn("stopped the runs: Desklet needs a newer desklet on this computer", "version", u.Version,
			"minimum", u.Minimum)
	}
	h.setStatus(func(s *hoststate.Status) { s.UpdateRequired = &u })
}

func (h *Host) waitUpdate(ctx context.Context, exe os.FileInfo, gen string) error {
	retry := time.Now().Add(h.opts.UpdateRetry)
	for wait := time.Until(retry); wait > 0; wait = time.Until(retry) {
		if !sleep(ctx, min(h.opts.ConnPoll, wait)) {
			return nil
		}

		if conn, err := h.opts.Dir.LoadConnection(); err == nil && conn.Generation != gen {
			return nil
		}
		if _, err := h.opts.Dir.Store().Load(); errors.Is(err, credentials.ErrNotLoggedIn) {
			return nil
		}

		now, err := os.Stat(h.opts.ServiceExe)
		if exe != nil && (errors.Is(err, fs.ErrNotExist) || err == nil && !os.SameFile(exe, now)) {
			return errUpdated
		}
	}
	return nil
}

func (h *Host) waitCredential(ctx context.Context) (credentials.Credentials, string, bool) {
	var warned string
	for {
		cred, err := h.opts.Dir.Store().Load()
		if err == nil {
			conn, cerr := h.opts.Dir.LoadConnection()
			if cerr == nil {
				return cred, conn.Generation, true
			}
			err = cerr
		}
		if !errors.Is(err, credentials.ErrNotLoggedIn) && err.Error() != warned {
			warned = err.Error()
			h.log.Warn("could not read the connection", "err", err)
		}

		h.setStatus(func(s *hoststate.Status) {
			if s.State != hoststate.StateConnectAgain {
				s.State = hoststate.StateNotConnected
			}
		})
		if !sleep(ctx, h.opts.ConnPoll) {
			return credentials.Credentials{}, "", false
		}
	}
}

func (h *Host) waitReset(ctx context.Context, gen string) bool {
	for sleep(ctx, h.opts.ConnPoll) {
		if conn, err := h.opts.Dir.LoadConnection(); err == nil && conn.Generation != gen {
			return true
		}
		if _, err := h.opts.Dir.Store().Load(); errors.Is(err, credentials.ErrNotLoggedIn) {
			return true
		}
	}
	return false
}

func (h *Host) waitGeneration(ctx context.Context, gen string) bool {
	for {
		if conn, err := h.opts.Dir.LoadConnection(); err == nil && conn.Generation != gen {
			return true
		}
		if !sleep(ctx, h.opts.ConnPoll) {
			return false
		}
	}
}

func (h *Host) session(ctx context.Context, cred credentials.Credentials, gen string) (err error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()

	server, tokens, api := h.client(cred)
	gw := gateway.New(gateway.Opts{Endpoint: server + "/mcp", HTTP: h.http, Tokens: tokens, Limiter: h.limiter, Log: h.log,
		Session: h.sessionID})
	gw.Start(sctx)

	home, _ := os.UserHomeDir()
	c := &connector{
		api: api, dir: h.opts.Dir, log: h.log, version: h.opts.Version, maxRuns: h.opts.MaxRuns, home: home,
		osVer: osVersion(), wait: h.opts.SyncWait, minPoll: h.opts.SyncGap, backoff: h.opts.Backoff, status: h.setStatus,
		protect: h.opts.Protection, offerWake: make(chan struct{}, 1), branchWake: make(chan struct{}, 1),
	}
	exe, _ := os.Executable()
	sup := NewSupervisor(SupervisorOpts{
		API: api, Gateway: gw, Dir: h.opts.Dir, Exe: exe, Env: h.opts.Env,
		Worktrees: h.worktrees, copies: h.copies, Forge: h.opts.Forge, Log: h.log,
		Version: h.opts.Version, MaxRuns: h.opts.MaxRuns, KeepAwake: h.opts.KeepAwake, Rereport: c.report,
		Stale: c.markStale, CheckBranches: c.wakeBranches, ServerHas: c.serverHas, Backoff: h.opts.Backoff, Changed: h.writeRuns,
		Process: h.process, Released: h.released,
	})
	c.sup = sup

	h.statusMu.Lock()
	h.sup = sup
	h.statusMu.Unlock()
	h.setStatus(func(s *hoststate.Status) { s.Server, s.State, s.LastError = server, hoststate.StateRunning, "" })
	h.log.Info("connecting to Desklet", "server", server)

	defer func() { h.end(sup, err) }()

	if err := c.retry(sctx, "check the runs left from before", sup.Reconcile); err != nil {
		return err
	}
	c.setRuntimes(h.Detect(sctx))
	if err := c.retry(sctx, "report the state", c.report); err != nil {
		return err
	}

	lctx, stopLoops := context.WithCancel(sctx)
	var loops sync.WaitGroup
	defer func() {
		stopLoops()
		loops.Wait()
	}()

	errs := make(chan error, 7)
	loop := func(what string, fn func(context.Context) error) {
		loops.Go(func() { errs <- guard(h.log, what, func() error { return fn(lctx) }) })
	}
	loop("the sync loop", c.syncLoop)
	loop("the connection watch", func(ctx context.Context) error { return h.watchConnection(ctx, gen) })
	loop("the config watch", func(ctx context.Context) error { return h.watchConfig(ctx, c) })
	loop("the branch watch", func(ctx context.Context) error { return h.watchBranches(ctx, c) })
	loop("the program watch", func(ctx context.Context) error { return h.watchRuntimes(ctx, c) })
	loop("the program check", c.offerLoop)
	loop("the pull request watch", func(ctx context.Context) error { return h.watchPRs(ctx, c, api) })
	return <-errs
}

func (h *Host) Report(ctx context.Context) (hoststate.StatusHost, *hoststate.Evaluation, error) {
	unlock, err := h.opts.Dir.Lock()
	if err != nil {
		return hoststate.StatusHost{}, nil, err
	}
	defer unlock()

	h.newSession()

	cred, err := h.opts.Dir.Store().Load()
	if err != nil {
		return hoststate.StatusHost{}, nil, err
	}
	cfg, err := h.opts.Dir.LoadConfig()
	if err != nil {
		return hoststate.StatusHost{}, nil, err
	}

	_, _, api := h.client(cred)
	home, _ := os.UserHomeDir()
	eval := h.opts.Protection.Evaluate(ctx)
	detected := h.Detect(ctx)
	rts := runtimeReport(detected, eval, cfg.FullAccessAllowedAt != nil)
	offers := matchingOffers(h.opts.Dir, h.log, detected, eval, h.opts.Version)
	g := gitops.New(gitops.Opts{})
	st := buildState(cfg, rts, offers, eval, home, osVersion(), h.opts.Version, h.opts.MaxRuns,
		folderBranches(ctx, g, cfg.Folders, h.log))
	st.Git, st.GH = gitTools(ctx, g, h.opts.Forge)
	res, err := api.PutState(ctx, st)
	if err != nil {
		return hoststate.StatusHost{}, nil, err
	}
	return hoststate.StatusHost{ID: res.Host.ID, Name: res.Host.Name}, eval.Status(detected), nil
}

func (h *Host) client(cred credentials.Credentials) (string, *credentials.TokenSource, *hostapi.Client) {
	server := strings.TrimRight(cred.Server, "/")
	tokens := credentials.NewTokenSource(credentials.TokenSourceOpts{
		Server: cred.Server, Store: h.opts.Dir.Store(), Refresher: oauth.New(oauth.Opts{BaseURL: server, HTTP: h.http}),
	})
	api := hostapi.New(hostapi.Opts{
		BaseURL: server, Tokens: tokens, HTTP: h.http, UserAgent: hostapi.UserAgent(h.opts.Version), Limiter: h.limiter,
		Session: h.sessionID, Accepted: h.acceptSession,
	})
	return server, tokens, api
}

// a runner that outlived its connection leaves its record to the current one, which already reconciled
func (h *Host) released(origin *Supervisor, run string) {
	h.statusMu.Lock()
	cur := h.sup
	h.statusMu.Unlock()
	if cur != nil && cur != origin {
		cur.adoptRun(run)
	}
}

func (h *Host) end(sup *Supervisor, err error) {
	if !errors.Is(err, errDisconnected) {
		sup.StopAll(context.Background(), TextStop)
		return
	}

	sup.StopAll(context.Background(), "")
	recs, rerr := h.opts.Dir.Runs()
	if rerr != nil {
		h.log.Warn("could not read the run records", "err", rerr)
	}
	for _, rec := range recs {
		if rec.ReapOnly {
			continue
		}
		if derr := h.opts.Dir.DeleteRun(rec.Run); derr != nil {
			h.log.Warn("could not remove the run record", "run", rec.Run, "err", derr)
		}
	}
}

func (h *Host) watchConnection(ctx context.Context, gen string) error {
	for sleep(ctx, h.opts.ConnPoll) {
		conn, err := h.opts.Dir.LoadConnection()
		if err == nil && conn.Generation != gen {
			h.log.Info("the computer was connected again; restarting the session")
			return errReconnect
		}
		if _, err := h.opts.Dir.Store().Load(); errors.Is(err, credentials.ErrNotLoggedIn) {
			h.log.Info("the host credential was removed")
			return errReconnect
		}
	}
	return ctx.Err()
}

func (h *Host) watchConfig(ctx context.Context, c *connector) error {
	for sleep(ctx, h.opts.ConfigPoll) {
		cfg, err := h.opts.Dir.LoadConfig()
		if err != nil {
			h.log.Warn("could not read the config", "err", err)
			continue
		}
		if cfg.Revision == c.reportedRevision() {
			continue
		}
		h.applyPath()
		if err := c.retry(ctx, "report the state", c.report); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (h *Host) watchBranches(ctx context.Context, c *connector) error {
	tick := time.NewTicker(h.opts.BranchPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		case <-c.branchWake:
		}
		c.checkBranches(ctx)
	}
}

func (h *Host) applyPath() {
	if h.opts.SetPath == nil {
		return
	}

	unsafe, err := runtimes.AgentWritable(h.opts.Dir)
	if err != nil {
		h.log.Warn("could not read the config", "err", err)
	}

	current := os.Getenv("PATH")
	kept, dropped := runtimes.SafePath(current, unsafe)
	if kept != current {
		h.opts.SetPath(kept)
	}

	if h.pathDropped == nil {
		h.pathDropped = map[string]bool{}
	}
	for _, p := range dropped {
		if !h.pathDropped[p] {
			h.pathDropped[p] = true
			h.log.Warn("left a PATH folder out: agents can change it", "path", p)
		}
	}

	if h.pathLogged {
		return
	}
	h.pathLogged = true
	tools := []string{"git"}
	if h.opts.GOOS == "linux" {
		tools = append(tools, "bwrap")
	}
	for _, tool := range tools {
		found, err := exec.LookPath(tool)
		if err != nil {
			found = "not found"
		}
		h.log.Info("found a program", tool, found)
	}
}

func (h *Host) watchRuntimes(ctx context.Context, c *connector) error {
	marker := h.opts.Dir.RuntimesChanged()
	seen := fileTime(marker)
	next := time.Now().Add(h.opts.RuntimePoll)

	inst := &installs{host: h, busy: map[string]bool{}}
	defer inst.wg.Wait()
	c.mu.Lock()
	inst.start(ctx, c.runtimes)
	c.mu.Unlock()

	for sleep(ctx, h.opts.ConfigPoll) {
		touched := fileTime(marker)
		if touched.Equal(seen) && time.Now().Before(next) {
			continue
		}
		seen, next = touched, time.Now().Add(h.opts.RuntimePoll)

		rts := h.Detect(ctx)
		inst.start(ctx, rts)
		changed := c.setRuntimes(rts)
		if !c.dropUnavailable() && !changed {
			continue
		}
		h.log.Info("checking the agent programs and protection again", "programs_changed", changed)
		if err := c.retry(ctx, "report the state", c.report); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type installs struct {
	host *Host
	wg   sync.WaitGroup
	mu   sync.Mutex
	busy map[string]bool
}

func (in *installs) start(ctx context.Context, rts []runtimes.Detected) {
	for _, d := range rts {
		in.mu.Lock()
		run := d.NeedsInstall && !in.busy[d.Spec.ID]
		in.busy[d.Spec.ID] = in.busy[d.Spec.ID] || run
		in.mu.Unlock()

		if run {
			in.wg.Go(guarded(in.host.log, "the adapter install", func() { in.install(ctx, d.Spec) }))
		}
	}
}

func (in *installs) install(ctx context.Context, s runtimes.Spec) {
	h := in.host
	defer func() {
		in.mu.Lock()
		delete(in.busy, s.ID)
		in.mu.Unlock()
	}()

	exe, err := os.Executable()
	if err != nil {
		h.log.Warn("could not install the ACP adapter", "runtime", s.ID, "err", err)
		return
	}
	installer := runtimes.Installer{Dir: h.opts.Dir, Env: h.opts.Env, Exe: exe, Log: h.log}
	if err := installer.Install(ctx, s); err != nil {
		h.log.Warn("could not install the ACP adapter", "runtime", s.ID, "err", err)
		return
	}

	h.log.Info("installed the ACP adapter", "runtime", s.ID)
	if err := h.opts.Dir.MarkRuntimesChanged(); err != nil {
		h.log.Warn("could not mark the agent programs changed", "err", err)
	}
}

func (h *Host) Detect(ctx context.Context) []runtimes.Detected {
	rts := runtimes.Detect(ctx, h.opts.Specs, h.opts.Dir, h.opts.Env)
	for i := range rts {
		rts[i].ChatGPT = h.chatgpt[rts[i].Spec.ID]
	}
	return rts
}

func (h *Host) heartbeat(ctx context.Context) {
	beat := guarded(h.log, "the status heartbeat", h.writeRuns)
	for sleep(ctx, h.opts.Heartbeat) {
		beat()
	}
}

func (h *Host) tidy(ctx context.Context) {
	tidy := guarded(h.log, "the daily tidy", func() {
		h.pruneRunLogs()

		h.statusMu.Lock()
		sup := h.sup
		h.statusMu.Unlock()
		if sup != nil {
			sup.PruneHomes()
		}
	})
	for sleep(ctx, h.opts.Tidy) {
		tidy()
	}
}

func (h *Host) pruneRunLogs() {
	if err := h.opts.Dir.PruneRunLogs(time.Now().Add(-runLogKeep)); err != nil {
		h.log.Warn("could not remove old run logs", "err", err)
	}
}

func (h *Host) writeRuns() {
	h.statusMu.Lock()
	sup := h.sup
	h.statusMu.Unlock()

	var runs []hoststate.StatusRun
	if sup != nil {
		runs = sup.Runs()
	}
	h.setStatus(func(s *hoststate.Status) { s.Runs = runs })
}

func (h *Host) setStatus(fn func(*hoststate.Status)) {
	h.statusMu.Lock()
	defer h.statusMu.Unlock()
	if h.stopped {
		return
	}

	fn(&h.status)
	if h.status.Runs == nil {
		h.status.Runs = []hoststate.StatusRun{}
	}
	h.status.HeartbeatAt = time.Now().UTC()
	if err := h.opts.Dir.SaveStatus(h.status); err != nil {
		h.log.Warn("could not write the status", "err", err)
	}
}
