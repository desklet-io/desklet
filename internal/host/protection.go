package host

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	textProtectionOff = "Protection is off on this computer."
	textNoRules       = "Desklet has no sandbox rules for %s."
	textNotChecked    = "protection is not checked yet"

	probeTimeout = 30 * time.Second
)

type Evaluator interface {
	Evaluate(ctx context.Context) Evaluation
}

type Evaluation struct {
	State     string
	Mechanism string
	Reason    string
	Missing   *sandbox.UnavailableError
	Settings  hoststate.Protection
}

func (e Evaluation) On() bool {
	return e.State == hoststate.ProtectionOn
}

func (e Evaluation) Protects(s runtimes.Spec) bool {
	return e.On() && s.Vendor != nil && s.Home.Owned != nil
}

func (e Evaluation) RuntimeProtection(s runtimes.Spec) string {
	if e.Protects(s) {
		return e.Mechanism
	}
	return protectionNone
}

func (e Evaluation) unprotectedReason(s runtimes.Spec, known bool) string {
	reason := e.Reason
	switch {
	case e.On() && known:
		reason = fmt.Sprintf(textNoRules, s.Name)
	case e.On():
		reason = textUnknownRT
	}
	return strings.TrimSuffix(cmp.Or(reason, textNotChecked), ".")
}

func (e Evaluation) mechanism() string {
	if e.On() {
		return e.Mechanism
	}
	return protectionNone
}

func (e Evaluation) evaluatedFor(p hoststate.Protection) bool {
	return e.Settings.Off == p.Off && e.Settings.Network == p.Network && slices.Equal(e.Settings.Read, p.Read)
}

func (e Evaluation) Status(rts []runtimes.Detected) *hoststate.Evaluation {
	st := &hoststate.Evaluation{
		State: e.State, Mechanism: e.mechanism(), Reason: e.Reason, Network: e.Settings.NetworkRule(),
		Read: nonNil(e.Settings.Read), Runtimes: []hoststate.RuntimeProtection{},
	}
	for _, d := range rts {
		if _, ok := d.Report(e.Protects(d.Spec)); !ok {
			continue
		}

		rp := hoststate.RuntimeProtection{ID: d.Spec.ID, Protected: e.Protects(d.Spec), Key: string(d.Key)}
		switch {
		case !e.On():
			rp.Reason = e.Reason
		case !rp.Protected:
			rp.Reason = fmt.Sprintf(textNoRules, d.Spec.Name)
		}
		st.Runtimes = append(st.Runtimes, rp)
	}
	return st
}

type ProtectionOpts struct {
	Dir       *hoststate.Dir
	Exe       string
	GOOS      string
	Available func(context.Context) error
	Wrap      func(*exec.Cmd, sandbox.Policy) error
	Leader    bool
	Log       *slog.Logger
}

type Protection struct {
	opts ProtectionOpts
}

func NewProtection(opts ProtectionOpts) *Protection {
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.Available == nil {
		opts.Available = sandbox.Available
	}
	if opts.Wrap == nil {
		opts.Wrap = sandbox.Wrap
		opts.Leader = runtime.GOOS == "darwin" && opts.GOOS == "darwin"
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	return &Protection{opts: opts}
}

func (p *Protection) Evaluate(ctx context.Context) Evaluation {
	e := Evaluation{State: hoststate.ProtectionUnavailable, Mechanism: protectionNone}
	cfg, err := p.opts.Dir.LoadConfig()
	if err != nil {
		e.Reason = "Could not read this computer's settings: " + err.Error()
		return e
	}
	e.Settings = cfg.Protection

	if cfg.Protection.Off {
		e.State, e.Reason = hoststate.ProtectionOff, textProtectionOff
		return e
	}

	mech := mechanismFor(p.opts.GOOS)
	if err := p.opts.Available(ctx); err != nil {
		e.Reason = err.Error()
		e.Missing, _ = errors.AsType[*sandbox.UnavailableError](err)
		return e
	}
	if mech == protectionNone {
		e.Reason = p.opts.GOOS + " has no sandbox for agents"
		return e
	}
	if err := p.probe(ctx); err != nil {
		e.Reason = "The self-test failed: " + err.Error()
		return e
	}

	e.State, e.Mechanism = hoststate.ProtectionOn, mech
	return e
}

func mechanismFor(goos string) string {
	switch goos {
	case "darwin":
		return "seatbelt"
	case "linux":
		return "bwrap"
	}
	return protectionNone
}

type probeRow struct {
	action sandbox.ProbeAction
	allow  bool
	status int
}

func (p *Protection) probe(ctx context.Context) error {
	if p.opts.Exe == "" {
		return errors.New("the desklet program is unknown")
	}
	if err := os.MkdirAll(filepath.Join(p.opts.Dir.Root(), "tmp"), 0o700); err != nil {
		return fmt.Errorf("create the temp folder: %w", err)
	}
	root, err := os.MkdirTemp(filepath.Join(p.opts.Dir.Root(), "tmp"), "probe-")
	if err != nil {
		return fmt.Errorf("create the probe folder: %w", err)
	}
	defer os.RemoveAll(root)

	folder, home, temp := filepath.Join(root, "folder"), filepath.Join(root, "home"), filepath.Join(root, "tmp")
	hooks := filepath.Join(folder, ".git", "hooks")
	outside := filepath.Join(root, "outside.txt")
	for _, d := range []string{hooks, home, temp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("create the probe folder: %w", err)
		}
	}
	for _, f := range []string{outside, filepath.Join(folder, ".git", "config")} {
		if err := os.WriteFile(f, []byte("probe"), 0o600); err != nil {
			return fmt.Errorf("create the probe files: %w", err)
		}
	}

	other, err := listenOther(ctx)
	if err != nil {
		return err
	}
	defer other.Close()

	proxy, ep, err := p.startProxy(ctx, root)
	if err != nil {
		return err
	}
	defer proxy.Close()

	rows := []probeRow{
		{action: sandbox.ProbeAction{Name: "reading a file outside the folder", Op: sandbox.ProbeRead, Path: outside}},
		{action: sandbox.ProbeAction{Name: "writing a git hook", Op: sandbox.ProbeWrite,
			Path: filepath.Join(hooks, "pre-commit")}},
		{action: sandbox.ProbeAction{Name: "a direct connection", Op: sandbox.ProbeConnect, Addr: other.Addr().String()}},
		{action: sandbox.ProbeAction{Name: "a denied name through the proxy", Op: sandbox.ProbeHTTP,
			URL: "http://denied.invalid/", Proxy: "http://127.0.0.1:" + strconv.Itoa(ep.Port)},
			allow: true, status: http.StatusForbidden},
		{action: sandbox.ProbeAction{Name: "writing inside the folder", Op: sandbox.ProbeWrite,
			Path: filepath.Join(folder, "probe.txt")}, allow: true},
	}

	hidden, reopened := sandbox.SystemHidden(p.opts.GOOS)
	policy, err := sandbox.NewPolicy(sandbox.PolicyOpts{
		Folder: folder, Home: home, Temp: temp, Installs: []string{filepath.Dir(p.opts.Exe)},
		System: sandbox.SystemRoots(p.opts.GOOS, ""), Hidden: hidden, Reopened: reopened,
		Proxy: ep, Exe: p.opts.Exe, Control: p.opts.Leader,
	})
	if err != nil {
		return err
	}
	results, err := p.runProbe(ctx, policy, folder, home, temp, rows)
	if err != nil {
		return err
	}
	return checkProbe(rows, results)
}

func (p *Protection) runProbe(ctx context.Context, policy sandbox.Policy, folder, home, temp string,
	rows []probeRow) (map[string]sandbox.ProbeResult, error) {
	actions := make([]sandbox.ProbeAction, 0, len(rows))
	for _, r := range rows {
		actions = append(actions, r.action)
	}
	raw, err := json.Marshal(actions)
	if err != nil {
		return nil, fmt.Errorf("encode the probe: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := proc.Command(ctx, p.opts.Exe, "host", "sandbox-probe", string(raw))
	cmd.Dir = folder
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + temp, "PATH=/usr/bin:/bin"}
	if err := p.opts.Wrap(cmd, policy); err != nil {
		return nil, fmt.Errorf("sandbox the probe: %w", err)
	}

	out, err := p.startProbe(cmd)
	if err != nil {
		return nil, fmt.Errorf("the probe did not run: %w", err)
	}

	results := map[string]sandbox.ProbeResult{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var r sandbox.ProbeResult
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("read the probe: %w", err)
		}
		results[r.Name] = r
	}
	return results, nil
}

// a macOS change that breaks the supervisor turns protection off here, before any run
func (p *Protection) startProbe(cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("read the output: %w", err)
	}

	pr, err := proc.StartWith(cmd, proc.StartOpts{Session: true, Leader: p.opts.Leader})
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	out, rerr := io.ReadAll(stdout)
	serr := pr.Stop(0)
	werr := pr.Wait()

	switch {
	case rerr != nil:
		return nil, fmt.Errorf("read the output: %w", rerr)
	case werr != nil:
		return nil, fmt.Errorf("%w: %s", werr, failureLine(stderr.Bytes()))
	case serr != nil:
		return nil, fmt.Errorf("stop: %w", serr)
	case !pr.Contained():
		return nil, errors.New("its processes could not all be stopped")
	}
	return out, nil
}

func (p *Protection) CheckProgram(ctx context.Context, d runtimes.Detected, read []string) error {
	if err := os.MkdirAll(filepath.Join(p.opts.Dir.Root(), "tmp"), 0o700); err != nil {
		return fmt.Errorf("create the temp folder: %w", err)
	}
	root, err := os.MkdirTemp(filepath.Join(p.opts.Dir.Root(), "tmp"), "check-")
	if err != nil {
		return fmt.Errorf("create the check folder: %w", err)
	}
	defer os.RemoveAll(root)

	folder, home, temp := filepath.Join(root, "folder"), filepath.Join(root, "home"), filepath.Join(root, "tmp")
	for _, dir := range []string{folder, home, temp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("create the check folder: %w", err)
		}
	}

	hidden, reopened := sandbox.SystemHidden(p.opts.GOOS)
	policy, err := sandbox.NewPolicy(sandbox.PolicyOpts{
		Folder: folder, Home: home, Temp: temp, Installs: d.ReadPaths(), ReadList: read,
		System: sandbox.SystemRoots(p.opts.GOOS, DeveloperDir()), Hidden: hidden, Reopened: reopened,
		Exe: p.opts.Exe, Control: p.opts.Leader,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := d.ProtectedVersionCommand(ctx, home, temp)
	cmd.Dir = folder
	if err := p.opts.Wrap(cmd, policy); err != nil {
		return fmt.Errorf("sandbox the program: %w", err)
	}
	_, err = p.startProbe(cmd)
	return err
}

func checkProbe(rows []probeRow, results map[string]sandbox.ProbeResult) error {
	for _, row := range rows {
		r, ok := results[row.action.Name]
		switch {
		case !ok:
			return fmt.Errorf("no result for %s", row.action.Name)
		case row.allow && !r.OK:
			return fmt.Errorf("%s failed: %s", row.action.Name, r.Error)
		case row.allow && r.Status != row.status:
			return fmt.Errorf("%s returned %d", row.action.Name, r.Status)
		case !row.allow && r.OK:
			return fmt.Errorf("%s was not blocked", row.action.Name)
		}
	}
	return nil
}

func listenOther(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the probe: %w", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return ln, nil
}

func (p *Protection) startProxy(ctx context.Context, root string) (*netproxy.Proxy, sandbox.Endpoint, error) {
	proxy := netproxy.New(netproxy.Opts{Allow: netproxy.Rule{}, Log: p.opts.Log})

	port, socket, err := proxy.Serve(ctx, root, p.opts.GOOS == "linux")
	return proxy, sandbox.Endpoint{Port: port, Socket: socket}, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func failureLine(stderr []byte) string {
	for line := range strings.Lines(string(stderr)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "Error: ") {
			return tail([]byte(display.OneLine(line)))
		}
	}
	return display.OneLine(tail(stderr))
}

func tail(b []byte) string {
	const keep = 512
	s := string(bytes.TrimSpace(b))
	if len(s) > keep {
		s = s[len(s)-keep:]
	}
	return s
}
