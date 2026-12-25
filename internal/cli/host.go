package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
	"github.com/desklet-io/desklet/internal/service"
)

const (
	connectHint = "run `desklet host connect`"
	updateHint  = "update desklet the way you installed it"

	connectReportWait = 15 * time.Second
	folderReportWait  = 5 * time.Second
	reportPoll        = 100 * time.Millisecond
)

type HostCommand struct {
	HostOptions `group:"Host Options"`

	Connect          HostConnectCommand          `command:"connect" description:"connect this computer to Desklet so it can run your agents"`
	AllowUnprotected HostAllowUnprotectedCommand `command:"allow-unprotected" description:"allow agents on this computer to run with your full access, for your tasks only"`
	AllowFullAccess  HostAllowFullAccessCommand  `command:"allow-full-access" description:"allow agents that can change any of your files, for your tasks only"`
	Folder           HostFolderCommand           `command:"folder" description:"manage the folders agents may work in"`
	Status           HostStatusCommand           `command:"status" description:"show this computer's connection, programs, folders and runs"`
	Protection       HostProtectionCommand       `command:"protection" subcommands-optional:"yes" description:"show or change how agents on this computer are protected"`
	Doctor           HostDoctorCommand           `command:"doctor" description:"check protection and what agents connect to"`
	Login            HostLoginCommand            `command:"login" description:"sign in to an agent program, or store its key (--key)"`
	Logs             HostLogsCommand             `command:"logs" description:"print the host's log or a run's log"`
	Run              HostRunCommand              `command:"run" description:"run the host in the foreground until stopped"`
	Install          HostInstallCommand          `command:"install" description:"start the host now and whenever you log in"`
	Uninstall        HostUninstallCommand        `command:"uninstall" description:"stop starting the host at login; keep the connection"`
	ResetIdentity    HostResetIdentityCommand    `command:"reset-identity" description:"remove a connection copied from another computer"`
}

type HostOptions struct {
	Dir string `long:"host-dir" env:"DESKLET_HOST_DIR" description:"the host directory (default: ~/.desklet/host)"`
}

type hostAuthError struct {
	err error
}

func (e *hostAuthError) Error() string { return e.err.Error() }
func (e *hostAuthError) Unwrap() error { return e.err }

func hostErr(err error) error {
	if errors.Is(err, credentials.ErrNotLoggedIn) || errors.Is(err, credentials.ErrLoginRequired) ||
		errors.Is(err, hostapi.ErrUnauthorized) {
		return &hostAuthError{err: err}
	}
	return err
}

func describeHostAuth(e *hostAuthError) errorView {
	if errors.Is(e.err, credentials.ErrNotLoggedIn) {
		return errorView{Message: "this computer is not connected to Desklet", Hint: connectHint}
	}
	return errorView{Message: "this computer's connection was removed or expired", Hint: connectHint}
}

func (c Common) hostDir() (*hoststate.Dir, error) {
	root := c.HostDir
	if root == "" {
		var err error
		if root, err = hoststate.DefaultDir(); err != nil {
			return nil, err
		}
	}
	return hoststate.Open(root)
}

func (c Common) checkHostServer(dir *hoststate.Dir) error {
	if c.Server == "" {
		return nil
	}
	want, err := normalizeServer(c.Server)
	if err != nil {
		return err
	}
	cred, err := dir.Store().Load()
	if err != nil || cred.Server == want {
		return nil
	}
	return fmt.Errorf("this computer is connected to %s, not %s; --server applies only to `desklet host connect`",
		cred.Server, want)
}

func (c Common) newHost(dir *hoststate.Dir) *host.Host {
	return host.New(host.Opts{Dir: dir, Log: c.logger(), Version: c.Version, HTTP: c.HTTPClient(), Specs: c.seams.specs,
		Protection: c.protection(dir), Forge: c.seams.forge})
}

func (c Common) specs() []runtimes.Spec {
	if c.seams.specs != nil {
		return c.seams.specs
	}
	return runtimes.Builtin()
}

func (c Common) service() (*service.Service, error) {
	if c.seams.service != nil {
		return c.seams.service()
	}
	return service.New(service.Opts{})
}

func (c Common) folderRules(dir *hoststate.Dir) folders.Rules {
	var r folders.Rules
	if c.seams.folderRules != nil {
		r = c.seams.folderRules()
	} else {
		r = folders.DefaultRules(runtime.GOOS, os.Getenv)
	}
	r.DenyTree = append(r.DenyTree, folders.Denied{Path: dir.Root(), Reason: folders.ReasonOwn})
	r.Programs = programDirs(dir)
	return r
}

func programDirs(dir *hoststate.Dir) []string {
	svc, _ := dir.LoadService()
	path := svc.Path
	if path == "" {
		path = os.Getenv("PATH")
	}

	var dirs []string
	for _, e := range filepath.SplitList(path) {
		if filepath.IsAbs(e) {
			dirs = append(dirs, e)
		}
	}
	var exes []string
	if svc.Exe != "" {
		exes = append(exes, svc.Exe)
	}
	if exe, err := os.Executable(); err == nil {
		exes = append(exes, exe)
	}
	for _, exe := range exes {
		dirs = append(dirs, filepath.Dir(exe))
		if target, err := filepath.EvalSymlinks(exe); err == nil {
			dirs = append(dirs, filepath.Dir(target))
		}
	}
	return dirs
}

func (c Common) reportWait(d time.Duration) time.Duration {
	if c.seams.reportWait > 0 {
		return c.seams.reportWait
	}
	return d
}

func hostRunning(dir *hoststate.Dir) bool {
	unlock, err := dir.Lock()
	if err != nil {
		return errors.Is(err, hoststate.ErrLocked)
	}
	unlock()
	return false
}

func markRuntimesChanged(p printer, dir *hoststate.Dir) {
	if err := dir.MarkRuntimesChanged(); err != nil {
		p.info("warning: the running host notices the change within %d minutes: %v", int(host.RuntimePoll.Minutes()), err)
	}
}

func updateRequired(dir *hoststate.Dir, version string) *hoststate.Update {
	st, err := dir.LoadStatus()
	if err != nil || st.UpdateRequired == nil || st.UpdateRequired.Version != version {
		return nil
	}
	return st.UpdateRequired
}

func updateLine(u hoststate.Update) string {
	needs := "a newer version"
	if u.Minimum != "" {
		needs = u.Minimum + " or newer"
	}
	return fmt.Sprintf("Update required: this computer runs desklet %s; Desklet needs %s", u.Version, needs)
}

func (c Common) waitStatus(dir *hoststate.Dir, d time.Duration, done func(hoststate.Status) bool) bool {
	deadline := time.Now().Add(c.reportWait(d))
	for {
		if st, err := dir.LoadStatus(); err == nil && done(st) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-c.Ctx.Done():
			return false
		case <-time.After(reportPoll):
		}
	}
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

func displayPath(p string) string {
	return display.ReportPath(homeDir(), p)
}

func hostSandboxInit(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	code, err := sandbox.RunInit(ctx, args, stdin, stdout, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "desklet: %s\n", err)
	}
	return code
}

func hostSandboxProbe(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var actions []sandbox.ProbeAction
	if len(args) != 1 || json.Unmarshal([]byte(args[0]), &actions) != nil {
		_, _ = fmt.Fprintln(stderr, "desklet: sandbox-probe needs the actions as one JSON argument")
		return 2
	}

	if err := sandbox.RunProbe(ctx, actions, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "desklet: %s\n", err)
		return 1
	}
	return 0
}
