package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const (
	defaultRuns  = 2
	setupGuide   = "https://github.com/desklet-io/desklet/blob/master/docs/host.md"
	pasteAgain   = "open a new terminal window and paste the same line again"
	updateScript = "curl -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | sh"

	wslIdleText = `Windows stops WSL, and Desklet with it, soon after you close the last WSL window.
To keep agents working, add this to the file .wslconfig in your Windows user folder:

  [general]
  instanceIdleTimeout=-1

Then run ` + "`wsl --shutdown`" + ` in PowerShell and open WSL again.
How to do it: ` + setupGuide + `#windows`
)

type SetupCommand struct {
	Args       SetupArgs `positional-args:"yes"`
	FullAccess bool      `long:"full-access" description:"also allow agents that can change any of your files, after a question"`
	Name       string    `long:"name" description:"the name this computer shows in Desklet (default: its host name)"`
	NoBrowser  bool      `long:"no-browser" description:"print the link without opening a browser"`

	CommonHandler
}

type SetupArgs struct {
	Program string `positional-arg-name:"program" description:"claude-code, codex or gemini; asks when left out"`
}

type setupView struct {
	Server    string `json:"server"`
	Connected bool   `json:"connected"`
	Installed bool   `json:"installed"`
	Program   string `json:"program,omitempty"`
	SignedIn  bool   `json:"signedIn"`
}

func (cmd *SetupCommand) Execute([]string) error {
	if cmd.Args.Program != "" {
		if _, err := cmd.spec(cmd.Args.Program); err != nil {
			return err
		}
	}
	if !cmd.terminal(cmd.Stdin, cmd.Stderr) {
		return &flags.Error{Type: flags.ErrRequired, Message: "setup asks questions, so it needs a terminal; without one, " +
			"run `desklet host connect`, `desklet host install` and `desklet host login <program> --key`"}
	}
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}

	eval, err := cmd.checkProtection(dir)
	if err != nil {
		return err
	}
	runsItself, err := cmd.checkService(dir)
	if err != nil {
		return err
	}

	var newlyAllowed bool
	if cmd.FullAccess {
		if newlyAllowed, err = cmd.askFullAccess(dir); err != nil {
			return err
		}
	}

	server, fullAccessReset, err := cmd.connectStep(dir)
	if err != nil {
		return err
	}
	if cmd.FullAccess && fullAccessReset {
		if newlyAllowed, err = cmd.confirmFullAccess("setup stopped: this computer is connected, but full access is not " +
			"allowed"); err != nil {
			return err
		}
	}
	if newlyAllowed {
		// saved only now: a failed connect must not leave the previous account with the new permission
		if _, err := cmd.setFullAccess(dir, true); err != nil {
			return err
		}
	}
	if !runsItself {
		if err := cmd.startStep(dir); err != nil {
			return err
		}
	}
	program, err := cmd.programStep(dir, eval)
	if err != nil {
		return err
	}

	p := cmd.printer()
	if !runsItself && inWSL() {
		p.info("\n%s", wslIdleText)
	}
	if p.json {
		return p.printJSON(setupView{Server: server, Connected: true, Installed: true, Program: program, SignedIn: program != ""})
	}
	_, err = fmt.Fprintln(p.out, "\nDone. Go back to Desklet in your browser.")
	return err
}

func inWSL() bool {
	return os.Getenv("WSL_DISTRO_NAME") != ""
}

func (cmd *SetupCommand) checkProtection(dir *hoststate.Dir) (host.Evaluation, error) {
	for {
		eval := cmd.protection(dir).Evaluate(cmd.Ctx)
		if eval.On() {
			return eval, nil
		}
		cfg, err := dir.LoadConfig()
		if err != nil {
			return eval, err
		}

		p := cmd.printer()
		reason := strings.TrimSuffix(eval.Reason, ".")
		switch {
		case cfg.UnprotectedAllowedAt != nil:
			p.info("Agents on this computer run without protection, as you allowed (%s).", lowerFirst(reason))
			return eval, nil
		case eval.State == hoststate.ProtectionOff:
			p.info("%s. Agents start only after you run `desklet host protection on` or `desklet host allow-unprotected`.", reason)
			return eval, nil
		}

		if eval.Missing != nil && len(eval.Missing.Commands) > 0 {
			cmd.showCommands("Desklet can't protect this computer from agents yet: "+eval.Missing.Reason+".",
				eval.Missing.In, eval.Missing.Commands)
		} else {
			p.info("Desklet can't protect this computer from agents: %s.\nWhat it needs: %s#requirements", lowerFirst(reason), setupGuide)
		}
		if err := cmd.again("check again", "nothing was changed. To run agents without protection, with your full access "+
			"and only for your own tasks, run `desklet host allow-unprotected`, then set up again"); err != nil {
			return eval, err
		}
	}
}

func (cmd *SetupCommand) askFullAccess(dir *hoststate.Dir) (newlyAllowed bool, err error) {
	cfg, err := dir.LoadConfig()
	if err != nil {
		return false, err
	}

	if cfg.FullAccessAllowedAt != nil {
		cmd.printer().info("Agents that can change any of your files are already allowed on this computer.")
		return false, nil
	}

	return cmd.confirmFullAccess("setup stopped: nothing was changed")
}

func (cmd *SetupCommand) confirmFullAccess(refused string) (bool, error) {
	if err := cmd.confirm(confirmation{text: "\n" + fullAccessText, refused: refused,
		action: "allow, or set up without --full-access"}); err != nil {
		return false, err
	}
	return true, nil
}

// runsItself: a host started by hand or by a container, on a computer with no login service
func (cmd *SetupCommand) checkService(dir *hoststate.Dir) (runsItself bool, err error) {
	svc, err := cmd.service()
	if err != nil {
		return false, err
	}

	for {
		err := svc.Available(cmd.Ctx)
		if err == nil {
			return false, nil
		}
		if cmd.Ctx.Err() != nil {
			return false, context.Cause(cmd.Ctx)
		}
		if hostRunning(dir) {
			cmd.printer().info("Desklet already runs on this computer, without a login service.")
			return true, nil
		}

		const problem = "Desklet can't start by itself on this computer yet: "
		_, noSystemd := os.Stat("/run/systemd/system")
		switch {
		case noSystemd != nil && inWSL():
			cmd.showCommands(problem+"systemd is off in WSL.", "", []string{`printf '[boot]\nsystemd=true\n' | sudo tee -a /etc/wsl.conf`})
			cmd.showCommands("Then restart WSL, open it again and paste the same line.", "PowerShell on Windows",
				[]string{"wsl --shutdown"})
		case noSystemd != nil || errors.Is(err, exec.ErrNotFound):
			cmd.printer().info(problem + "it has no systemd.")
		default:
			cmd.showCommands(problem+"your systemd user session is not running.", "",
				[]string{`sudo loginctl enable-linger "$USER"`, "export XDG_RUNTIME_DIR=/run/user/$(id -u)"})
			cmd.printer().info("Then paste the same line again in that terminal.")
		}
		if err := cmd.again("check again", "nothing was changed. To keep the host running yourself, run "+
			"`desklet host connect`, then `desklet host run`"); err != nil {
			return false, err
		}
	}
}

func (cmd *SetupCommand) connectStep(dir *hoststate.Dir) (server string, fullAccessReset bool, err error) {
	cred, err := dir.Store().Load()
	if err != nil && !errors.Is(err, credentials.ErrNotLoggedIn) {
		return "", false, err
	}

	connected := err == nil
	if connected && cmd.Server != "" {
		want, err := normalizeServer(cmd.Server)
		if err != nil {
			return "", false, err
		}
		connected = cred.Server == want
	}
	if connected {
		if connected, err = cmd.stillConnected(dir); err != nil {
			return "", false, err
		}
	}

	p := cmd.printer()
	if connected {
		p.info("This computer is already connected to %s. If the page still waits for a new computer, this one is in its list "+
			"already.\nTo connect it to another Desklet account, run `desklet host connect --force`.", cred.Server)
		if cmd.Name != "" {
			p.info("--name is not used: it names a new connection.")
		}
		return cred.Server, false, nil
	}

	connect := HostConnectCommand{Name: cmd.Name, NoBrowser: cmd.NoBrowser, Force: true, CommonHandler: cmd.CommonHandler,
		again: "paste the same line again"}
	conn, err := connect.connect(dir)
	if err != nil {
		return "", false, err
	}
	p.info("%s", strings.Join(conn.lines(), "\n"))
	if conn.outdated {
		return "", false, errOutdated
	}
	return conn.server, conn.fullAccessReset, nil
}

var errOutdated = errors.New("this desklet is too old for Desklet, and pasting the same line does not update it: " + updateHint +
	", then set up again. If you installed it with the pasted line, update with:\n  " + updateScript)

func (cmd *SetupCommand) stillConnected(dir *hoststate.Dir) (bool, error) {
	if hostRunning(dir) {
		if updateRequired(dir, cmd.Version) != nil {
			return false, errOutdated
		}
		st, err := dir.LoadStatus()
		if err != nil {
			return false, err
		}
		if st.State == hoststate.StateReplaced {
			return false, errors.New("this computer does no work for Desklet: " + replacedHint)
		}
		return st.State != hoststate.StateConnectAgain, nil
	}

	_, _, err := cmd.newHost(dir).Report(cmd.Ctx)
	if err == nil || errors.Is(err, hoststate.ErrLocked) {
		return true, nil
	}
	if _, ok := errors.AsType[*hostapi.UpdateRequiredError](err); ok {
		return false, errOutdated
	}
	if _, ok := errors.AsType[*hostAuthError](hostErr(err)); ok {
		return false, nil
	}
	return false, fmt.Errorf("check this computer's connection: %w", err)
}

func (cmd *SetupCommand) startStep(dir *hoststate.Dir) error {
	svc, err := cmd.service()
	if err != nil {
		return err
	}
	installed, _, err := svc.State(cmd.Ctx)
	if err != nil {
		return err
	}

	install := HostInstallCommand{MaxRuns: defaultRuns, KeepAwake: runtime.GOOS == "darwin", CommonHandler: cmd.CommonHandler}
	want, dropped, err := install.safeService(dir)
	if err != nil {
		return err
	}
	saved, err := dir.LoadService()
	if err != nil {
		return err
	}
	st, err := dir.LoadStatus()
	if err != nil {
		return err
	}

	p := cmd.printer()
	if installed && saved == want && hostRunning(dir) && st.Version == cmd.Version {
		p.info("Desklet already runs on this computer.")
		return nil
	}
	if installed && checkMaxRuns(st.MaxRuns) == nil {
		install.MaxRuns, install.KeepAwake = st.MaxRuns, st.KeepAwake
	}
	if n := len(st.Runs); n > 0 && hostRunning(dir) {
		p.info("\nDesklet has to start again on this computer, which stops the work agents do now (%d running).", n)
		if err := cmd.again("start it again now", "agents keep working; paste the same line when they finish"); err != nil {
			return err
		}
	}
	if err := install.install(dir, svc, want, dropped); err != nil {
		return err
	}
	if inWSL() {
		p.info("Desklet now runs in WSL, and starts whenever you open it.")
		return nil
	}
	p.info("Desklet now runs on this computer, and starts whenever you log in.")
	if install.KeepAwake && runtime.GOOS == "darwin" {
		p.info("This Mac doesn't go to sleep by itself while agents work. Closing the lid still puts it to sleep.")
	}
	return nil
}

func (cmd *SetupCommand) programStep(dir *hoststate.Dir, eval host.Evaluation) (id string, err error) {
	id = cmd.Args.Program
	if id == "" {
		if id, err = cmd.pickProgram(dir); id == "" || err != nil {
			return "", err
		}
	}
	spec, err := cmd.spec(id)
	if err != nil {
		return "", err
	}

	if err := cmd.waitProgram(dir, spec); err != nil {
		return "", err
	}
	p := cmd.printer()
	var tried bool
	var signErr error
	for !cmd.programReady(dir, spec, eval) {
		if tried {
			if signErr == nil {
				signErr = errors.New("the sign-in did not finish")
			}
			p.info("Not signed in to %s: %v.", spec.Name, signErr)
			if err := cmd.again("try again", "not signed in to "+spec.Name+"; paste the same line to go on"); err != nil {
				return "", err
			}
		}

		signErr = cmd.signIn(dir, spec, cmd.usesProtection(spec, eval))
		if cmd.Ctx.Err() != nil {
			return "", context.Cause(cmd.Ctx)
		}
		tried = true
	}

	markRuntimesChanged(p, dir)
	p.info("%s is ready.", spec.Name)
	return id, nil
}

func (cmd *SetupCommand) pickProgram(dir *hoststate.Dir) (string, error) {
	for {
		var names, ids []string
		for _, d := range cmd.newHost(dir).Detect(cmd.Ctx) {
			if d.Program != "" {
				names, ids = append(names, d.Spec.Name), append(ids, d.Spec.ID)
			}
		}
		if len(ids) > 0 {
			i, err := cmd.choose("Which program should your agents use?", append(names, "Skip"))
			if err != nil || i == len(ids) {
				return "", err
			}
			return ids[i], nil
		}

		p := cmd.printer()
		p.info("\nThis computer has no program for agents yet. Install one of these:")
		for _, s := range cmd.specs() {
			p.info("  %s: %s", s.Name, s.InstallPage)
		}
		if err := cmd.again("check again", "no program found; once one is installed, "+pasteAgain); err != nil {
			return "", err
		}
		markRuntimesChanged(p, dir)
	}
}

func (cmd *SetupCommand) detect(dir *hoststate.Dir, spec runtimes.Spec) runtimes.Detected {
	for _, d := range cmd.newHost(dir).Detect(cmd.Ctx) {
		if d.Spec.ID == spec.ID {
			return d
		}
	}
	return runtimes.Detected{Spec: spec}
}

func (cmd *SetupCommand) programReady(dir *hoststate.Dir, spec runtimes.Spec, eval host.Evaluation) bool {
	r, ok := cmd.detect(dir, spec).Report(cmd.usesProtection(spec, eval))
	return ok && r.SignedIn
}

// a full-access run uses the program's own sign-in, never the stored key
func (cmd *SetupCommand) usesProtection(spec runtimes.Spec, eval host.Evaluation) bool {
	return !cmd.FullAccess && eval.Protects(spec)
}

func (cmd *SetupCommand) waitProgram(dir *hoststate.Dir, spec runtimes.Spec) error {
	p := cmd.printer()
	for checked := false; ; checked = true {
		d := cmd.detect(dir, spec)
		if d.Runnable() || d.NeedsInstall {
			if checked {
				markRuntimesChanged(p, dir)
			}
			return nil
		}

		name, page := spec.Name, spec.InstallPage
		if d.NeedsNode() {
			name, page = runtimes.NodeName, runtimes.NodeInstallPage
			p.info("\n%s needs %s, with npm. Get it here: %s", spec.Name, name, page)
		} else {
			p.info("\n%s. Get %s here: %s", d.Problem, name, page)
		}
		if checked {
			p.info("Already installed it? Then %s.", pasteAgain)
		}
		if err := cmd.again("check again", name+" is still missing or too old; once it is installed, "+pasteAgain); err != nil {
			return err
		}
	}
}

func (cmd *SetupCommand) signIn(dir *hoststate.Dir, spec runtimes.Spec, protected bool) error {
	program := func() error {
		_, err := cmd.signInProgram(dir, spec, nil)
		return err
	}
	if !protected {
		return program()
	}

	var names []string
	var ways []func() error
	if spec.ChatGPT != nil {
		names, ways = append(names, "My ChatGPT plan"), append(ways, program)
	}
	if spec.Plan != nil {
		names, ways = append(names, spec.Plan.Name), append(ways, func() error { return cmd.signInPlan(dir, spec) })
	}
	names, ways = append(names, upperFirst(spec.KeyName)), append(ways, func() error { return cmd.signInKey(dir, spec) })

	i := 0
	if len(ways) > 1 {
		var err error
		if i, err = cmd.choose("How do you pay for "+spec.Name+"?", names); err != nil {
			return err
		}
	}
	return ways[i]()
}

func (cmd *SetupCommand) signInKey(dir *hoststate.Dir, spec runtimes.Spec) error {
	spec.KeyText = spec.KeyName
	_, noCredits, err := cmd.askKey(dir, spec)
	if err != nil {
		return err
	}

	p := cmd.printer()
	markRuntimesChanged(p, dir)
	if noCredits {
		p.info("%s", cmd.addCredits(spec))
	}
	return nil
}

func (cmd *SetupCommand) showCommands(problem, where string, commands []string) {
	if where == "" {
		where = "another terminal window"
	}
	cmd.printer().info("\n%s\nRun this in %s:\n\n  %s\n", problem, where, strings.Join(commands, "\n  "))
}

func (cmd *SetupCommand) again(action, stopped string) error {
	_, _ = fmt.Fprintf(cmd.Stderr, "Press Enter to %s, or type stop: ", action)
	line, err := cmd.readAnswer()
	if cmd.Ctx.Err() != nil {
		return context.Cause(cmd.Ctx)
	}
	if err != nil || strings.EqualFold(line, "stop") {
		return errors.New("setup stopped: " + stopped)
	}
	return nil
}

func (cmd *SetupCommand) choose(question string, options []string) (int, error) {
	p := cmd.printer()
	p.info("\n%s", question)
	for i, o := range options {
		p.info("  %d  %s", i+1, o)
	}

	for {
		_, _ = fmt.Fprintf(cmd.Stderr, "Type a number, 1 to %d: ", len(options))
		line, err := cmd.readAnswer()
		if err != nil {
			return 0, fmt.Errorf("read the answer: %w", err)
		}
		if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(options) {
			return n - 1, nil
		}
	}
}
