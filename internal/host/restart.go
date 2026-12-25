package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
)

const (
	statusRestarted  = "Started again on %s with this computer's new settings"
	textNotRestarted = "%s could not be started again with this computer's new settings: it did not stop."

	promptRestarted   = "You were started again with this computer's new settings."
	promptRestartRead = "You were started again and can now read %s."
	promptRestartGone = "You can no longer read %s."
)

func (r *runner) replyText(ctx context.Context, msgs []hostapi.TaskMessage) (string, error) {
	text := replyPrompt(msgs)
	settings, ok := r.changedSettings(ctx)
	if !ok {
		return text, nil
	}

	network, read := r.sbx.network, r.sbx.read
	fresh, err := r.restart(ctx, settings)
	switch {
	case err != nil:
		return "", err
	case fresh:
		return r.firstText() + "\n\n" + text, nil
	}
	return r.restartPrompt(network, read) + "\n\n" + text, nil
}

func (r *runner) settings() (hoststate.Protection, error) {
	if r.next != nil {
		return *r.next, nil
	}
	cfg, err := r.opts.Dir.LoadConfig()
	if err != nil {
		return hoststate.Protection{}, err
	}
	return cfg.Protection, nil
}

func (r *runner) changedSettings(ctx context.Context) (hoststate.Protection, bool) {
	if r.sbx == nil || r.ask != nil || r.opts.Evaluation == nil {
		return hoststate.Protection{}, false
	}

	deadline := time.NewTimer(r.opts.SettingsWait)
	defer deadline.Stop()
	tick := time.NewTicker(min(settingsPoll, r.opts.SettingsWait/10))
	defer tick.Stop()

	for {
		cfg, err := r.opts.Dir.LoadConfig()
		if err != nil {
			r.log.Warn("could not read the config", "err", err)
			return hoststate.Protection{}, false
		}
		p := cfg.Protection
		if p.Off || p.NetworkRule() == r.sbx.network && slices.Equal(r.readList(p.Read), r.sbx.read) {
			return hoststate.Protection{}, false
		}

		if ev := r.opts.Evaluation(); ev.evaluatedFor(p) {
			if !ev.Protects(r.rt.Spec) {
				r.log.Info("the protection settings changed but did not pass the self-test; the agent keeps its sandbox")
				return hoststate.Protection{}, false
			}
			return p, true
		}

		select {
		case <-tick.C:
		case <-deadline.C:
			r.log.Info("the protection settings changed but are not checked yet; the agent keeps its sandbox")
			return hoststate.Protection{}, false
		case <-ctx.Done():
			return hoststate.Protection{}, false
		case <-r.agentCtx.Done():
			return hoststate.Protection{}, false
		}
	}
}

func (r *runner) restart(ctx context.Context, settings hoststate.Protection) (fresh bool, err error) {
	r.log.Info("starting the agent again with the computer's new protection settings")
	if err := r.stopAgent(ctx); err != nil {
		return false, err
	}
	if err := r.restartStep("stopped"); err != nil {
		return false, err
	}
	if r.agentCtx.Err() != nil {
		return false, r.exitFailure()
	}

	r.next = &settings
	url, err := r.startAgent(ctx, r.rec.Cwd)
	r.next = nil
	if err != nil {
		return false, err
	}
	if err := r.restartStep("started"); err != nil {
		return false, err
	}

	sctx, cancel := context.WithTimeout(r.agentCtx, r.opts.StartTimeout)
	defer cancel()
	if err := r.initialize(sctx); err != nil {
		return false, err
	}
	sess, fresh, err := r.reopenSession(sctx, r.rec.Cwd, url)
	if err != nil {
		return false, err
	}
	if err := r.applyOptions(sctx, sess); err != nil {
		return false, err
	}

	r.mu.Lock()
	r.sess = sess
	mode := r.mode
	r.mu.Unlock()
	if mode != "" {
		if err := r.setMode(sctx, sess, mode); err != nil {
			r.log.Info("could not stop asking again, the run asks before each step", "mode", mode, "err", logErr(err))
			r.events.status(fmt.Sprintf(statusAsks, r.start.Agent.Name, r.computer))
		}
	}
	if err := r.restartStep("ready"); err != nil {
		return false, err
	}

	r.events.status(fmt.Sprintf(statusRestarted, r.computer))
	if !fresh {
		return false, nil
	}

	r.rec.SessionID = r.sessionID
	r.save()
	r.recordHomeSession()
	return true, r.post(ctx, hostapi.RunStateReq{State: stateRunning, RuntimeSessionID: r.sessionID, Branch: r.rec.Branch})
}

func (r *runner) restartStep(step string) error {
	if r.opts.RestartStep != nil {
		r.opts.RestartStep(step)
	}
	if r.stopping.Load() {
		return errStopped
	}
	return nil
}

// stopAgent ends the agent's process but not its session, so the next process can reopen it
func (r *runner) stopAgent(ctx context.Context) error {
	r.mu.Lock()
	r.spawned++
	p, conn, exited, grace := r.proc, r.conn, r.exited, r.grace
	r.mu.Unlock()

	err := p.Stop(grace)
	_ = conn.Close()
	select {
	case <-exited:
	case <-time.After(exitWait):
		err = cmp.Or(err, errors.New("the agent did not exit"))
	}

	r.checkGit(ctx)
	r.closeSandbox()
	r.sbx.proxy = nil
	if r.runLog != nil {
		_ = r.runLog.Close()
		r.runLog = nil
	}

	if err == nil {
		return nil
	}
	r.log.Warn("could not stop the agent to start it again", "err", err)
	if errors.Is(err, proc.ErrUncontained) {
		r.markUncontained()
		r.events.flush(ctx)
	}
	return failf(textNotRestarted, r.rt.Spec.Name)
}

func (r *runner) reopenSession(ctx context.Context, cwd, url string) (sess acp.Session, fresh bool, err error) {
	servers := mcpServers(url)
	if sess, err = r.reopenVia(ctx, r.sessionID, cwd, servers); err == nil {
		r.resumed = true
		return sess, false, nil
	}
	if r.agentCtx.Err() != nil || ctx.Err() != nil {
		return acp.Session{}, false, r.agentFailure(ctx, err)
	}
	r.log.Info("could not reopen the session", "err", logErr(err))
	r.events.status(statusNewSess)

	if sess, err = r.conn.NewSession(ctx, cwd, servers); err != nil {
		return acp.Session{}, false, r.agentFailure(ctx, err)
	}
	if !validSession(sess.SessionID) {
		return acp.Session{}, false, failf(textBadSession, r.rt.Spec.Name)
	}
	r.setSession(sess.SessionID)
	r.resumed = false
	return sess, true, nil
}

func (r *runner) restartPrompt(network string, read []string) string {
	home, _ := os.UserHomeDir()
	added, removed := readChange(home, read, r.sbx.read), readChange(home, r.sbx.read, read)

	line := promptRestarted
	if len(added) > 0 {
		line = fmt.Sprintf(promptRestartRead, strings.Join(added, ", "))
	}
	if len(removed) > 0 {
		line += "\n" + fmt.Sprintf(promptRestartGone, strings.Join(removed, ", "))
	}
	if r.sbx.network != network {
		line += "\n" + networkPrompt(r.sbx.network)
	}

	if hidden := hiddenPrompt(r.sbx.hidden); len(removed) > 0 && hidden != "" {
		line += "\n\n" + hidden
	}
	return line
}

func readChange(home string, before, after []string) []string {
	var changed []string
	for _, p := range after {
		if !slices.Contains(before, p) {
			changed = append(changed, homeText(home, p))
		}
	}
	return changed
}
