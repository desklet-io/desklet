package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

type HostDoctorCommand struct {
	CommonHandler
}

type doctorView struct {
	Computer            string               `json:"computer"`
	Destinations        []destinationView    `json:"destinations"`
	AgentsReach         []string             `json:"agentsReach"`
	Protection          hoststate.Evaluation `json:"protection"`
	FullAccessAllowedAt *time.Time           `json:"fullAccessAllowedAt"`
	Hidden              []hiddenView         `json:"hidden"`
	HiddenFrom          string               `json:"hiddenFrom"`
	Git                 gitView              `json:"git"`
	Problems            []problemView        `json:"problems"`
}

const (
	hiddenFromService  = "service"
	hiddenFromTerminal = "terminal"
)

var hiddenFromText = map[string]string{hiddenFromService: "the service's PATH", hiddenFromTerminal: "this terminal's PATH"}

type destinationView struct {
	Host   string `json:"host"`
	Reason string `json:"reason"`
}

type hiddenView struct {
	Add      string   `json:"add,omitempty"`
	Entries  []string `json:"entries"`
	Programs []string `json:"programs"`
	Shim     bool     `json:"shim"`
}

type problemView struct {
	Problem string `json:"problem"`
	Fix     string `json:"fix,omitempty"`
}

func (cmd *HostDoctorCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}
	cfg, err := dir.LoadConfig()
	if err != nil {
		return err
	}

	v := doctorView{Computer: cfg.Name, FullAccessAllowedAt: cfg.FullAccessAllowedAt,
		Destinations: []destinationView{}, Hidden: []hiddenView{}, Problems: []problemView{}}
	cred, err := dir.Store().Load()
	switch {
	case err == nil:
		v.Destinations = append(v.Destinations,
			destinationView{Host: cred.Server, Reason: "Desklet: tasks, work logs and the agents' tools"})
	case errors.Is(err, credentials.ErrNotLoggedIn):
		v.Problems = append(v.Problems, problemView{Problem: "this computer is not connected to Desklet", Fix: connectHint})
	default:
		return err
	}

	rts := cmd.newHost(dir).Detect(cmd.Ctx)
	v.Protection = *cmd.protection(dir).Evaluate(cmd.Ctx).Status(rts)
	reported := slices.DeleteFunc(slices.Clone(rts), func(d runtimes.Detected) bool {
		return !slices.ContainsFunc(v.Protection.Runtimes, func(rp hoststate.RuntimeProtection) bool { return rp.ID == d.Spec.ID })
	})
	v.Destinations = append(v.Destinations, vendorDestinations(reported, v.Protection)...)
	v.AgentsReach = agentsReach(v.Protection.Network, reported)

	update := updateRequired(dir, cmd.Version)
	if update != nil {
		v.Problems = append(v.Problems, problemView{Problem: updateLine(*update), Fix: updateHint})
	}
	v.Problems = append(v.Problems, protectionProblems(v.Protection, cfg.UnprotectedAllowedAt != nil, rts)...)
	v.Problems = append(v.Problems, cmd.startProblems(dir, reported, v.Protection)...)
	v.Git = cmd.gitFacts(cmd.Ctx, cfg.Folders)
	v.Problems = append(v.Problems, gitProblems(v.Git, slices.ContainsFunc(cfg.Folders, func(f hoststate.Folder) bool {
		return f.Git
	}))...)
	path, from := agentsPath(dir)
	v.HiddenFrom = from
	if v.Protection.State == hoststate.ProtectionOn {
		v.Hidden = hiddenViews(sandbox.Hidden(path, visibleRoots(reported, v.Protection.Read), cmd.readRules(dir)))
	}

	p := cmd.printer()
	if p.json {
		err = p.printJSON(v)
	} else {
		err = printDoctor(p, v, rts, dir.CustomRoot())
	}
	if err != nil {
		return err
	}

	if update != nil || v.Protection.State == hoststate.ProtectionUnavailable {
		return errSilentExit
	}
	return nil
}

func vendorDestinations(rts []runtimes.Detected, ev hoststate.Evaluation) []destinationView {
	var out []destinationView
	adapters := false
	for _, d := range rts {
		adapters = adapters || d.Spec.Adapter != nil
		if d.Spec.Vendor == nil {
			continue
		}

		reason := d.Spec.Name + "'s model calls"
		switch {
		case !runtimeProtected(ev, d.Spec.ID):
			reason += ", made by " + d.Spec.Name + " itself"
		case d.Key != "":
			reason += ", with the key stored here"
		default:
			reason += ", once a key is stored here"
		}
		out = append(out, destinationView{Host: hostName(d.Spec.Vendor.Upstream), Reason: reason})
		out = append(out, chatGPTDestinations(d, runtimeProtected(ev, d.Spec.ID))...)
	}

	if adapters {
		out = append(out, destinationView{Host: runtimes.NPMRegistry, Reason: "installing ACP adapters (outside any run)"})
	}
	return out
}

func chatGPTDestinations(d runtimes.Detected, protected bool) []destinationView {
	if d.Spec.ChatGPT == nil {
		return nil
	}

	reason := d.Spec.Name + "'s model calls on a ChatGPT plan"
	switch {
	case !protected:
		return []destinationView{{Host: hostName(d.Spec.ChatGPT.Upstream), Reason: reason + ", made by " + d.Spec.Name + " itself"}}
	case chatGPTReady(d):
		reason += ", with the sign-in stored here"
	default:
		reason += ", once you sign in here"
	}
	return []destinationView{
		{Host: hostName(d.Spec.ChatGPT.Upstream), Reason: reason},
		{Host: hostName(d.Spec.ChatGPT.TokenURL), Reason: "renewing " + d.Spec.Name + "'s ChatGPT sign-in"},
	}
}

func chatGPTReady(d runtimes.Detected) bool {
	return slices.ContainsFunc(d.Ways(), func(w runtimes.Way) bool { return w.Payment == runtimes.PaymentChatGPT && w.Ready })
}

func agentsReach(network string, rts []runtimes.Detected) []string {
	reach := []string{}
	if network == netproxy.NetworkOpen {
		return reach
	}

	if network == netproxy.NetworkRegistries {
		rule, _ := netproxy.RuleFor(network, nil)
		reach = append(reach, rule.Domains...)
	}
	for _, d := range rts {
		for _, name := range d.Spec.ExtraDomains {
			if !slices.Contains(reach, name) {
				reach = append(reach, name)
			}
		}
	}
	return reach
}

func protectionProblems(ev hoststate.Evaluation, unprotectedAllowed bool, rts []runtimes.Detected) []problemView {
	var out []problemView
	switch ev.State {
	case hoststate.ProtectionUnavailable:
		fix := "or run `desklet host protection off` and `desklet host allow-unprotected`: agents then take tasks " +
			"only from you"
		out = append(out, problemView{Problem: "protection is unavailable: " + lowerFirst(ev.Reason), Fix: fix})
	case hoststate.ProtectionOff:
		if !unprotectedAllowed {
			out = append(out, problemView{Problem: "protection is off and agents will not start",
				Fix: "run `desklet host protection on`, or `desklet host allow-unprotected`"})
		}
	}

	for _, rt := range ev.Runtimes {
		i := slices.IndexFunc(rts, func(d runtimes.Detected) bool { return d.Spec.ID == rt.ID })
		if !rt.Protected || rt.Key != "" || i >= 0 && chatGPTReady(rts[i]) {
			continue
		}

		problem := problemView{Problem: rt.ID + " has no key stored here", Fix: "run `desklet host login " + rt.ID + " --key`"}
		if i >= 0 {
			problem.Problem = rts[i].Spec.Name + " has no key stored here"
		}
		if i >= 0 && rts[i].Spec.ChatGPT != nil {
			problem.Problem = rts[i].Spec.Name + " has no ChatGPT sign-in and no key stored here"
			problem.Fix = "run `desklet host login " + rt.ID + "`, or `desklet host login " + rt.ID + " --key`"
		}
		out = append(out, problem)
	}
	return out
}

func (cmd *HostDoctorCommand) startProblems(dir *hoststate.Dir, rts []runtimes.Detected, ev hoststate.Evaluation) []problemView {
	check := cmd.seams.checkStart
	if check == nil {
		rules := cmd.readRules(dir)
		var read []string
		for _, path := range ev.Read {
			if resolved, err := rules.Check(path); err == nil {
				read = append(read, resolved)
			}
		}
		check = func(ctx context.Context, d runtimes.Detected) error {
			return cmd.realProtection(dir).CheckProgram(ctx, d, read)
		}
	}

	var out []problemView
	for _, d := range rts {
		if !runtimeProtected(ev, d.Spec.ID) {
			continue
		}
		if err := check(cmd.Ctx, d); err != nil {
			problem := problemView{Problem: d.Spec.Name + " does not start under protection: " + err.Error()}
			if d.Spec.InstallPage != "" {
				problem.Fix = "install it again as " + d.Spec.InstallPage + " says, then run `desklet host install`"
			}
			out = append(out, problem)
		}
	}
	return out
}

func visibleRoots(rts []runtimes.Detected, read []string) []string {
	roots := append(sandbox.SystemRoots(runtime.GOOS, host.DeveloperDir()), read...)
	for _, d := range rts {
		roots = append(roots, d.ReadPaths()...)
	}
	return roots
}

func agentsPath(dir *hoststate.Dir) (path, from string) {
	svc, _ := dir.LoadService()
	path, from = svc.Path, hiddenFromService
	if path == "" {
		path, from = os.Getenv("PATH"), hiddenFromTerminal
	}

	unsafe, _ := runtimes.AgentWritable(dir)
	kept, _ := runtimes.SafePath(path, unsafe)
	return kept, from
}

func hiddenViews(hidden []sandbox.HiddenFolder) []hiddenView {
	out := make([]hiddenView, 0, len(hidden))
	for _, h := range hidden {
		out = append(out, hiddenView{Add: h.Add, Entries: h.Entries, Programs: append([]string{}, h.Programs...), Shim: h.Shim})
	}
	return out
}

func runtimeProtected(ev hoststate.Evaluation, id string) bool {
	return slices.ContainsFunc(ev.Runtimes, func(rp hoststate.RuntimeProtection) bool { return rp.ID == id && rp.Protected })
}

func hostName(upstream string) string {
	if u, err := url.Parse(upstream); err == nil && u.Host != "" {
		return u.Host
	}
	return upstream
}

func printDoctor(p printer, v doctorView, rts []runtimes.Detected, hostDir string) error {
	var b strings.Builder
	line := func(label, value string) { fmt.Fprintf(&b, "%-15s%s\n", label, clean(value)) }

	name := "this computer"
	if v.Computer != "" {
		name = v.Computer
	}
	fmt.Fprintf(&b, "Desklet on %s\n\nTalks to\n", clean(name))
	width := 0
	for _, d := range v.Destinations {
		width = max(width, len(d.Host))
	}
	for _, d := range v.Destinations {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, clean(d.Host), clean(d.Reason))
	}
	if len(v.Destinations) == 0 {
		b.WriteString("  nothing\n")
	}
	fmt.Fprintf(&b, "Agents may reach  %s\n\n", clean(reachLine(v.Protection, v.AgentsReach)))

	line("Protection", protectionLine(v.Protection))
	if at := v.FullAccessAllowedAt; at != nil {
		line("Any file", fullAccessLine(*at)+"; they may connect anywhere")
	}
	line("Programs", programsLine(v.Protection, rts))
	line("Read list", readLine(v.Protection.Read))
	line("Hidden", hiddenLine(v.Hidden, v.HiddenFrom, hostDir))
	line("Git", gitLine(v.Git))
	line("Problems", problemsLine(v.Problems))
	_, err := fmt.Fprint(p.out, b.String())
	return err
}

func reachLine(ev hoststate.Evaluation, reach []string) string {
	switch network := ev.Network; {
	case ev.State != hoststate.ProtectionOn:
		return "anything: agents run without protection"
	case network == netproxy.NetworkOpen:
		return "any public address (network rule: open)"
	case len(reach) == 0:
		return "nothing else (network rule: model only)"
	case network == netproxy.NetworkRegistries:
		return strings.Join(reach, ", ") + " (network rule: registries)"
	}
	return strings.Join(reach, ", ") + " and nothing else (network rule: model only)"
}

func programsLine(ev hoststate.Evaluation, rts []runtimes.Detected) string {
	if len(ev.Runtimes) == 0 {
		return "none"
	}

	parts := make([]string, 0, len(ev.Runtimes))
	for _, rt := range ev.Runtimes {
		s := rt.ID
		i := slices.IndexFunc(rts, func(d runtimes.Detected) bool { return d.Spec.ID == rt.ID })
		if i >= 0 {
			s = strings.TrimSpace(rts[i].Spec.Name + " " + rts[i].Version)
		}

		plan := i >= 0 && chatGPTReady(rts[i])
		switch kind, ok := keyKinds[rt.Key]; {
		case !rt.Protected:
			s += " not protected: " + lowerFirst(strings.TrimSuffix(rt.Reason, "."))
		case plan && ok:
			s += " protected, ChatGPT plan signed in, " + kind + " stored"
		case plan:
			s += " protected, ChatGPT plan signed in"
		case ok:
			s += " protected, " + kind + " stored"
		default:
			s += " protected, no key: desklet host login " + rt.ID + " --key"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n"+strings.Repeat(" ", 15))
}

func hiddenLine(hidden []hiddenView, from, hostDir string) string {
	if len(hidden) == 0 {
		return "nothing on " + hiddenFromText[from]
	}

	var b strings.Builder
	b.WriteString("Programs agents can't run, on " + hiddenFromText[from] +
		" (`read add` lets every agent read the folder, read-only)")
	for _, h := range hidden {
		b.WriteString("\n  - " + hiddenFolderLine(h, hostDir))
	}
	return b.String()
}

func hiddenFolderLine(h hiddenView, hostDir string) string {
	shown := []string{h.Add}
	if h.Add == "" {
		shown = slices.Clone(h.Entries)
	}
	for i, p := range shown {
		shown[i] = displayPath(p)
	}

	s := strings.Join(shown, ", ")
	if len(h.Programs) > 0 {
		s += " (" + strings.Join(h.Programs, ", ") + ")"
	}

	switch {
	case h.Shim:
		return s + ": works only from your own terminal"
	case h.Add == "":
		return s + ": the read list can't hold this folder"
	}
	return s + ": " + sandbox.ReadAddCommand(homeDir(), hostDir, h.Add)
}

func problemsLine(problems []problemView) string {
	if len(problems) == 0 {
		return "none"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d", len(problems))
	for _, pr := range problems {
		b.WriteString("\n  - " + pr.Problem)
		if pr.Fix != "" {
			b.WriteString("; " + pr.Fix)
		}
	}
	return b.String()
}
