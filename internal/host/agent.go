package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	viaResume = "resume"
	viaLoad   = "load"
)

var sessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$`)

var errNoReopen = errors.New("the agent cannot resume a session")

func (r *runner) spawn(ctx context.Context, cwd string) (string, error) {
	tmpPath, logPathFor := r.opts.Dir.RunTemp, r.opts.Dir.RunLogPath
	id := r.start.Run
	if r.isOffer {
		tmpPath, logPathFor, id = r.opts.Dir.OfferTemp, r.opts.Dir.OfferLogPath, runtimes.OfferID(r.rt.Spec.ID, r.way)
	}

	tmp, err := tmpPath(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", fmt.Errorf("make the temp folder: %w", err)
	}
	r.tmp = tmp

	cmd, url, err := r.command(ctx, cwd, tmp)
	if err != nil {
		return "", err
	}

	logPath, err := logPathFor(id)
	if err != nil {
		return "", err
	}
	var left int64
	r.runLog, left, err = hoststate.OpenRunLog(logPath, maxRunLog)
	if err != nil {
		return "", err
	}
	cmd.Stderr = &cappedWriter{w: r.runLog, left: left}
	cmd.WaitDelay = time.Second

	inR, inW, err := os.Pipe()
	if err != nil {
		return "", fmt.Errorf("make the agent's stdin: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return "", fmt.Errorf("make the agent's stdout: %w", err)
	}
	cmd.Stdin, cmd.Stdout = inR, outW

	p, err := proc.StartWith(cmd, proc.StartOpts{Session: r.protected, Wrapper: r.protected && runtime.GOOS == "linux",
		Leader: r.protected && r.opts.Leader})
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		_, _ = inW.Close(), outR.Close()
		return "", err
	}
	exited := make(chan struct{})
	r.mu.Lock()
	r.spawned++
	spawned := r.spawned
	r.proc, r.conn, r.exited = p, acp.New(outR, inW, r, r.log), exited
	r.mu.Unlock()

	go func() {
		err := p.Wait()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			code = -1
		}

		r.mu.Lock()
		live := r.spawned == spawned
		if live {
			r.exitCode = code
		}
		r.mu.Unlock()

		close(exited)
		_ = outR.Close()
		if live {
			r.agentCancel()
		}
	}()

	return url, nil
}

// a full-access run would load, outside the sandbox, the agent settings a protected run left in the folder
func (r *runner) keepApart(cwd string) error {
	if r.protected {
		if err := r.opts.Dir.MarkProtectedWork(cwd); err != nil {
			return fmt.Errorf("record the protected work in the folder: %w", err)
		}
		return nil
	}
	if full, _ := runtimes.FullAccess(r.start.Agent.Options); !full {
		return nil
	}

	shared, err := r.opts.Dir.ProtectedWorkIn(cwd)
	if err != nil {
		return fmt.Errorf("check the folder for protected work: %w", err)
	}
	if shared {
		return failf(textSharedFolder, r.folder.Label)
	}
	return nil
}

func (r *runner) startAgent(ctx context.Context, cwd string) (url string, err error) {
	if err = r.keepApart(cwd); err == nil {
		url, err = r.spawn(ctx, cwd)
	}
	if err == nil {
		err = r.saveSpawned()
	}

	var f *failure
	switch {
	case err == nil:
		return url, nil
	case errors.As(err, &f):
		return "", err
	case r.protected:
		return "", failf(textSandbox, err.Error())
	default:
		return "", failf(textSpawn, r.rt.Spec.Name, err.Error())
	}
}

func (r *runner) saveSpawned() error {
	rec := r.proc.Record()
	r.rec.PID, r.rec.PGID, r.rec.Start, r.rec.Boot = rec.PID, rec.PGID, rec.Start, rec.Boot
	if err := r.opts.Dir.SaveRun(r.rec); err != nil {
		if serr := r.proc.Stop(0); serr != nil {
			r.log.Warn("could not stop the agent", "err", serr)
		}
		return fmt.Errorf("save the run record: %w", err)
	}
	return nil
}

func (r *runner) command(ctx context.Context, cwd, tmp string) (*exec.Cmd, string, error) {
	if r.protected {
		return r.protectedCommand(ctx, cwd, tmp)
	}

	urls, err := r.opts.Gateway.Add(r.start.Run, nil)
	if err != nil {
		return nil, "", fmt.Errorf("add the run to the gateway: %w", err)
	}

	home, err := r.opts.Dir.RuntimeHome(r.rt.Spec.ID)
	if err != nil {
		return nil, "", err
	}
	cmd, err := r.rt.Command(home, tmp)
	if err != nil {
		return nil, "", err
	}
	cmd.Dir = cwd
	r.limit(cmd)
	return cmd, urls.MCP, nil
}

// sandbox-init lowers its own limits before the agent starts; macOS has no way to change another process's limits
func (r *runner) limit(cmd *exec.Cmd) {
	if r.opts.Exe == "" || runtime.GOOS == "windows" || cmd.Err != nil {
		return
	}
	argv := append([]string{cmd.Path}, cmd.Args[1:]...)
	cmd.Path, cmd.Args = r.opts.Exe, append([]string{r.opts.Exe, "host", "sandbox-init"}, sandbox.BridgeArgs(nil, argv)...)
}

func (r *runner) initialize(ctx context.Context) error {
	info, err := r.conn.Initialize(ctx, acp.Implementation{Name: "desklet", Title: "Desklet", Version: r.opts.Version})
	if err != nil {
		return r.agentFailure(ctx, err)
	}
	if info.ProtocolVersion != acp.ProtocolVersion {
		return failf(textProtocol, r.rt.Spec.Name, info.ProtocolVersion, acp.ProtocolVersion)
	}
	if !info.AgentCapabilities.MCPCapabilities.HTTP {
		return failf(textNoHTTP, r.rt.Spec.Name)
	}

	caps := info.AgentCapabilities
	r.canClose = caps.SessionCapabilities.Close != nil
	r.resumeVia = ""
	switch {
	case caps.SessionCapabilities.Resume != nil:
		r.resumeVia = viaResume
	case caps.LoadSession:
		r.resumeVia = viaLoad
	}
	return nil
}

func mcpServers(url string) []acp.MCPServer {
	return []acp.MCPServer{{Type: "http", Name: runtimes.MCPServer, URL: url}}
}

func (r *runner) reopenVia(ctx context.Context, session, cwd string, servers []acp.MCPServer) (acp.Session, error) {
	switch r.resumeVia {
	case viaResume:
		return r.conn.ResumeSession(ctx, session, cwd, servers)
	case viaLoad:
		r.replaying.Store(true)
		defer r.replaying.Store(false)
		return r.conn.LoadSession(ctx, session, cwd, servers)
	default:
		return acp.Session{}, errNoReopen
	}
}

func (r *runner) session(ctx context.Context, cwd, url string) (acp.Session, error) {
	servers := mcpServers(url)

	switch {
	case r.start.Resume == nil:
	case !validSession(r.start.Resume.Session):
		r.log.Info("the session to resume has an unusable id")
		r.events.status(statusNewSess)
	case !r.sameWay(r.start.Resume.Session):
		r.log.Info("the session to resume paid another way", "payment", r.way)
		r.events.status(statusNewSess)
	default:
		sess, err := r.reopenVia(ctx, r.start.Resume.Session, cwd, servers)
		if err == nil {
			r.setSession(sess.SessionID)
			r.resumed = true
			r.events.status(statusResumed)
			return sess, nil
		}
		if r.agentCtx.Err() != nil || ctx.Err() != nil {
			return acp.Session{}, r.agentFailure(ctx, err)
		}
		r.log.Info("could not resume the session", "err", logErr(err))
		r.events.status(statusNewSess)
	}

	sess, err := r.conn.NewSession(ctx, cwd, servers)
	if err != nil {
		return acp.Session{}, r.agentFailure(ctx, err)
	}
	if !validSession(sess.SessionID) {
		return acp.Session{}, failf(textBadSession, r.rt.Spec.Name)
	}
	r.setSession(sess.SessionID)
	return sess, nil
}

func (r *runner) noteMoved(cwd string) {
	if !r.resumed {
		return
	}
	last, err := r.opts.Dir.SessionFolder(r.sessionID)
	if err != nil {
		r.log.Warn("could not read the session's folder", "err", err)
		return
	}
	r.moved = last != "" && last != cwd
}

func (r *runner) setSession(id string) {
	r.mu.Lock()
	r.sessionID = id
	r.mu.Unlock()
}

func (r *runner) agent() (conn *acp.Conn, session string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn, r.sessionID
}

func validSession(id string) bool {
	return sessionPattern.MatchString(id)
}

func (r *runner) agentFailure(ctx context.Context, err error) error {
	switch {
	case r.stopping.Load():
		return errStopped
	case errors.Is(err, acp.ErrClosed):
		return r.exitFailure()
	case r.agentCtx.Err() != nil:
		select {
		case <-r.exited:
			return r.exitFailure()
		default:
			return errStopped
		}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return failf(textStartTimeout, r.rt.Spec.Name)
	case acp.IsAuthRequired(err) && r.way == runtimes.PaymentChatGPT:
		return failf(textSignInAgain, r.rt.Spec.Name, r.rt.Spec.ID, r.computer)
	case acp.IsAuthRequired(err) && r.protected:
		return failf(textKeyRefused, r.rt.Spec.Name, r.rt.Spec.ID, r.computer)
	case acp.IsAuthRequired(err):
		return failf(textLogin, r.rt.Spec.Name, r.rt.Spec.ID, r.computer)
	}

	if f := r.gatewayFailure(); f != nil {
		return f
	}

	msg := err.Error()
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) {
		msg = rpcErr.Text()
	}
	if f := r.usageFailure(msg, len(msg), false); f != nil {
		return f
	}
	msg = strings.TrimSuffix(clip(msg, maxErrorText), ".")
	return agentFail(fmt.Sprintf(textError, r.rt.Spec.Name, msg), fmt.Sprintf(logAgentError, r.rt.Spec.Name))
}

// a protected run's gateway saw the limit itself, after an error; otherwise the program's own words name it, in an
// error or as a short last message that opens with the vendor's banner
func (r *runner) usageFailure(text string, maxText int, banner bool) *failure {
	gwReset, gwLimited := r.gatewayLimit()
	resetAt, ok := gwReset, gwLimited && !banner
	if !ok && text != "" && len(text) <= maxText && r.rt.Spec.UsageLimit != nil {
		resetAt, ok = r.rt.Spec.UsageLimit(text, time.Now(), banner)
		if ok && resetAt.IsZero() && gwLimited {
			resetAt = gwReset
		}
	}
	if !ok {
		return nil
	}
	name := r.rt.Spec.Name
	return &failure{text: fmt.Sprintf(textUsage, name), log: fmt.Sprintf(logUsage, name), kind: kindUsageLimit,
		resetAt: resetAt}
}

func (r *runner) gatewayFailure() error {
	if r.sbx == nil {
		return nil
	}

	spec, gw, run := r.rt.Spec, r.opts.Gateway, r.start.Run
	switch {
	case gw.SignInRefused(run):
		return failf(textSignInAgain, spec.Name, spec.ID, r.computer)
	case gw.NotIncluded(run):
		return failf(textNotIncluded, spec.Name, spec.ID, r.computer)
	case gw.NoCredits(run):
		return failf(textEmptyAccount, spec.Name, spec.KeyText, spec.BillingPage)
	}
	return nil
}

func (r *runner) gatewayLimit() (time.Time, bool) {
	if r.sbx == nil {
		return time.Time{}, false
	}
	return r.opts.Gateway.Limited(r.start.Run)
}

func (r *runner) exitFailure() error {
	code := -1
	select {
	case <-r.exited:
		r.mu.Lock()
		code = r.exitCode
		r.mu.Unlock()
	case <-time.After(exitWait):
	}
	return failf(textExit, r.rt.Spec.Name, code, r.start.Run)
}

type cappedWriter struct {
	w    io.Writer
	left int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.left > 0 {
		n := min(int64(len(p)), c.left)
		if _, err := c.w.Write(p[:n]); err != nil {
			return 0, err
		}
		c.left -= n
	}
	return len(p), nil
}
