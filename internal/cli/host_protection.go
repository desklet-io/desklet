package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	protectionOffText = "With protection off, agents on this computer take tasks only from you, and they start only " +
		"after `desklet host allow-unprotected`. Type yes to turn protection off."
	readHelp = "Let agents read folders outside their own, such as a toolchain in your home folder.\n\n" +
		"A protected agent reads only its folder, the system, its own program and the folders on this list. Agents " +
		"read a folder on the list but never change it, and files named like credentials (.npmrc, .netrc, …) inside " +
		"stay hidden. The list applies to every agent on this computer, including agents working on tasks from people " +
		"you share desks with. New runs see the change when they start; a running agent, with your next message. " +
		"`desklet host doctor` lists the programs on the agents' PATH that they can't run, with the " +
		"folder to add."
	readAddHelp = "Let every agent on this computer read a folder, never change it.\n\n" +
		"Add the folder that holds the tools agents need to run, such as ~/.local/share/mise/installs for the tools " +
		"mise installs. Files named like credentials (.npmrc, .netrc, …) inside stay hidden, and the home folder and " +
		"folders of keys and credentials can't be added. New runs see the folder when they start; a running agent, " +
		"with your next message."
	networkHelp = "Choose what agents may connect to.\n\n" +
		"model: only their model (default); registries: also the package registries; open: any public address."
	textRunningAgent = "A running agent gets it with your next message to it."
	networkOpenText  = "With the open network rule, agents on this computer may connect to any public address, so a " +
		"task can make them send the files of their folder anywhere. Type yes to allow."
)

var (
	mechanismNames = map[string]string{"seatbelt": "Seatbelt", "bwrap": "bubblewrap"}
	networkRules   = map[string]string{
		netproxy.NetworkModel:      "model only: agents reach nothing but their model, through this computer",
		netproxy.NetworkRegistries: "registries: their model and the package registries",
		netproxy.NetworkOpen:       "open: any public address",
	}
	keyKinds = map[string]string{string(gateway.KeyAPI): "API key", string(gateway.KeyOAuth): "setup token"}
)

type HostProtectionCommand struct {
	On      HostProtectionOnCommand      `command:"on" description:"protect the agents on this computer"`
	Off     HostProtectionOffCommand     `command:"off" description:"turn protection off: agents then take tasks only from you"`
	Network HostProtectionNetworkCommand `command:"network" description:"choose what agents may connect to: model, registries or open"`
	Read    HostProtectionReadCommand    `command:"read" description:"let agents read a folder outside their own, such as a toolchain"`

	CommonHandler
}

type HostProtectionOnCommand struct {
	CommonHandler
}

type HostProtectionOffCommand struct {
	Yes bool `long:"yes" description:"turn it off without asking"`

	CommonHandler
}

type HostProtectionNetworkArgs struct {
	Rule string `positional-arg-name:"rule" required:"yes" description:"model, registries or open"`
}

type HostProtectionNetworkCommand struct {
	Args HostProtectionNetworkArgs `positional-args:"yes"`
	Yes  bool                      `long:"yes" description:"allow the open rule without asking"`

	CommonHandler
}

type HostProtectionReadCommand struct {
	Add    HostProtectionReadAddCommand    `command:"add" description:"let every agent on this computer read a folder"`
	Remove HostProtectionReadRemoveCommand `command:"remove" description:"take a folder off the read list"`
}

type HostProtectionReadArgs struct {
	Path string `positional-arg-name:"path" required:"yes" description:"the folder"`
}

type HostProtectionReadAddCommand struct {
	Args HostProtectionReadArgs `positional-args:"yes"`

	CommonHandler
}

type HostProtectionReadRemoveCommand struct {
	Args HostProtectionReadArgs `positional-args:"yes"`

	CommonHandler
}

func (cmd *HostProtectionCommand) Execute([]string) error {
	return cmd.changeProtection(nil, nil)
}

func (cmd *HostProtectionOnCommand) Execute([]string) error {
	return cmd.changeProtection(nil, func(p *hoststate.Protection) error {
		p.Off = false
		return nil
	})
}

func (cmd *HostProtectionOffCommand) Execute([]string) error {
	a := &confirmation{yes: cmd.Yes, text: protectionOffText,
		retryCmd: "desklet host protection off --yes", refused: "protection stays on", action: "turn it off"}
	return cmd.changeProtection(a, func(p *hoststate.Protection) error {
		p.Off = true
		return nil
	})
}

func (cmd *HostProtectionNetworkCommand) Execute([]string) error {
	rule := cmd.Args.Rule
	if _, ok := networkRules[rule]; !ok {
		return usageError("invalid network rule %q: use model, registries or open", rule)
	}

	var a *confirmation
	if rule == netproxy.NetworkOpen {
		a = &confirmation{yes: cmd.Yes, text: networkOpenText,
			retryCmd: "desklet host protection network open --yes", refused: "the network rule stays", action: "allow"}
	}
	changed := false
	err := cmd.changeProtection(a, func(p *hoststate.Protection) error {
		changed = p.NetworkRule() != rule
		p.Network = rule
		return nil
	})
	if err != nil || !changed {
		return err
	}
	cmd.printer().info(textRunningAgent)
	return nil
}

func (cmd *HostProtectionReadAddCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	path, err := cmd.readRules(dir).Check(cmd.Args.Path)
	if err != nil {
		return err
	}

	added := false
	err = cmd.changeProtection(nil, func(p *hoststate.Protection) error {
		if !slices.Contains(p.Read, path) {
			p.Read, added = append(p.Read, path), true
		}
		return nil
	})
	if err != nil || !added {
		return err
	}

	p, shown := cmd.printer(), displayPath(path)
	p.info("Agents on this computer can now read %s, read-only. Files named like credentials (.npmrc, .netrc, …) stay "+
		"hidden. New agent runs get it when they start. "+textRunningAgent, shown)
	agents, _ := agentsPath(dir)
	if !holdsProgram(agents, path) {
		p.info("%s holds no program agents run. Every agent on this computer, including agents working on tasks from "+
			"people you share desks with, can now read the files in it, except those named like credentials.", shown)
	}
	return nil
}

func holdsProgram(pathEnv, folder string) bool {
	for _, entry := range filepath.SplitList(pathEnv) {
		in := []string{folder}
		if filepath.IsAbs(entry) && sandbox.Readable(in, entry) && len(sandbox.Programs([]string{entry}, in)) > 0 {
			return true
		}
	}
	return false
}

func (cmd *HostProtectionReadRemoveCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	names := readNames(cmd.readRules(dir).Home, cmd.Args.Path)

	return cmd.changeProtection(nil, func(p *hoststate.Protection) error {
		n := len(p.Read)
		p.Read = slices.DeleteFunc(p.Read, func(r string) bool { return slices.Contains(names, r) })
		if len(p.Read) == n {
			return fmt.Errorf("%s is not on the read list", cmd.Args.Path)
		}
		return nil
	})
}

func (c Common) changeProtection(a *confirmation, change func(*hoststate.Protection) error) error {
	dir, err := c.hostDir()
	if err != nil {
		return err
	}
	if err := c.checkHostServer(dir); err != nil {
		return err
	}
	cfg, err := dir.LoadConfig()
	if err != nil {
		return err
	}

	if change != nil {
		if cfg, err = c.applyProtectionChange(dir, cfg, a, change); err != nil {
			return err
		}
	}

	ev := c.protectionState(dir, cfg.Protection, folderReportWait, c.newHost(dir).Detect(c.Ctx))
	p := c.printer()
	if p.json {
		return p.printJSON(ev)
	}
	return printProtection(p, ev, c.specs())
}

func sameProtection(a, b hoststate.Protection) bool {
	return a.Off == b.Off && a.NetworkRule() == b.NetworkRule() && slices.Equal(a.Read, b.Read)
}

func (c Common) protectionState(dir *hoststate.Dir, settings hoststate.Protection, wait time.Duration,
	rts []runtimes.Detected) hoststate.Evaluation {
	if hostRunning(dir) {
		var ev hoststate.Evaluation
		if c.waitStatus(dir, wait, func(st hoststate.Status) bool {
			if st.Protection == nil || !reportedFor(*st.Protection, settings) {
				return false
			}
			ev = *st.Protection
			return true
		}) {
			return ev
		}
	}
	return *c.protection(dir).Evaluate(c.Ctx).Status(rts)
}

func reportedFor(ev hoststate.Evaluation, p hoststate.Protection) bool {
	return (ev.State == hoststate.ProtectionOff) == p.Off && ev.Network == p.NetworkRule() && slices.Equal(ev.Read, p.Read)
}

func (c Common) protection(dir *hoststate.Dir) host.Evaluator {
	if c.seams.protection != nil {
		return c.seams.protection(dir)
	}
	return c.realProtection(dir)
}

func (c Common) realProtection(dir *hoststate.Dir) *host.Protection {
	exe, _ := os.Executable()
	return host.NewProtection(host.ProtectionOpts{Dir: dir, Exe: exe, Log: c.logger()})
}

func (c Common) readRules(dir *hoststate.Dir) sandbox.ReadListRules {
	cliDir := c.ConfigDir
	if cliDir == "" {
		cliDir, _ = credentials.DefaultDir()
	}
	return sandbox.DefaultReadListRules(runtime.GOOS, c.folderRules(dir).Home, dir.Root(), cliDir)
}

func readNames(home, path string) []string {
	names := []string{path}
	if path == "~" {
		path = home
	} else if rest, ok := strings.CutPrefix(path, "~"+string(filepath.Separator)); ok {
		path = filepath.Join(home, rest)
	}
	if abs, err := filepath.Abs(path); err == nil {
		names = append(names, abs)
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			names = append(names, resolved)
		}
	}
	return names
}

func printProtection(p printer, ev hoststate.Evaluation, specs []runtimes.Spec) error {
	var b strings.Builder
	line := func(label, value string) { fmt.Fprintf(&b, "%-13s%s\n", label, clean(value)) }
	line("Protection:", protectionLine(ev))
	line("Network:", networkLine(ev.Network))
	line("Read list:", readLine(ev.Read))
	if _, err := fmt.Fprint(p.out, b.String()); err != nil {
		return err
	}

	rows := make([][]string, 0, len(ev.Runtimes))
	for _, rt := range ev.Runtimes {
		rows = append(rows, []string{runtimeName(specs, rt.ID), yesNo(rt.Protected), keyLine(rt),
			dash(lowerFirst(strings.TrimSuffix(rt.Reason, ".")))})
	}
	return section(p, "Programs", "none", rows, "PROGRAM", "PROTECTED", "KEY", "REASON")
}

func protectionLine(ev hoststate.Evaluation) string {
	switch ev.State {
	case hoststate.ProtectionOn:
		name, ok := mechanismNames[ev.Mechanism]
		if !ok {
			name = ev.Mechanism
		}
		return "on: " + name + ", self-test passed"
	case hoststate.ProtectionOff:
		return "off: agents take tasks only from you"
	}
	return "unavailable: " + lowerFirst(strings.TrimSuffix(ev.Reason, "."))
}

func networkLine(rule string) string {
	if s, ok := networkRules[rule]; ok {
		return s
	}
	return rule
}

func readLine(paths []string) string {
	if len(paths) == 0 {
		return "none: add one with `desklet host protection read add <path>`"
	}
	shown := make([]string, 0, len(paths))
	for _, p := range paths {
		shown = append(shown, displayPath(p))
	}
	return strings.Join(shown, ", ") + " (credential files inside stay hidden)"
}

func keyLine(rt hoststate.RuntimeProtection) string {
	if kind, ok := keyKinds[rt.Key]; ok {
		return kind
	}
	if rt.Protected {
		return "none: run `desklet host login " + rt.ID + " --key`"
	}
	return "none"
}

func (c Common) applyProtectionChange(dir *hoststate.Dir, cfg hoststate.Config, a *confirmation,
	change func(*hoststate.Protection) error) (hoststate.Config, error) {
	next := cfg.Protection
	next.Read = slices.Clone(next.Read)
	if err := change(&next); err != nil {
		return cfg, err
	}
	if sameProtection(next, cfg.Protection) {
		markRuntimesChanged(c.printer(), dir)
		return cfg, nil
	}

	if a != nil {
		if err := c.confirm(*a); err != nil {
			return cfg, err
		}
	}
	return dir.UpdateConfig(c.Ctx, func(cf *hoststate.Config) error { return change(&cf.Protection) })
}

func runtimeName(specs []runtimes.Spec, id string) string {
	if i := slices.IndexFunc(specs, func(s runtimes.Spec) bool { return s.ID == id }); i >= 0 {
		return specs[i].Name
	}
	return id
}
