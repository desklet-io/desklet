package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

type HostStatusCommand struct {
	CommonHandler
}

type hostStatusView struct {
	Connection     hostConnectionView    `json:"connection"`
	Service        hostServiceView       `json:"service"`
	UpdateRequired *hoststate.Update     `json:"updateRequired"`
	LastSyncAt     *time.Time            `json:"lastSyncAt"`
	LastError      string                `json:"lastError,omitempty"`
	Protection     hostProtectionView    `json:"protection"`
	Folders        []folderView          `json:"folders"`
	Programs       []programView         `json:"programs"`
	Runs           []hoststate.StatusRun `json:"runs"`
}

type hostConnectionView struct {
	Connected bool                  `json:"connected"`
	Server    string                `json:"server,omitempty"`
	Name      string                `json:"name,omitempty"`
	Host      *hoststate.StatusHost `json:"host"`
}

type hostServiceView struct {
	Installed bool       `json:"installed"`
	Running   bool       `json:"running"`
	State     string     `json:"state,omitempty"`
	PID       int        `json:"pid,omitempty"`
	Since     *time.Time `json:"since"`
}

type hostProtectionView struct {
	Protected            bool       `json:"protected"`
	UnprotectedAllowedAt *time.Time `json:"unprotectedAllowedAt"`
	FullAccessAllowedAt  *time.Time `json:"fullAccessAllowedAt"`
	hoststate.Evaluation
}

type programView struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Version   string       `json:"version,omitempty"`
	SignedIn  bool         `json:"signedIn"`
	Adapter   string       `json:"adapter"`
	Protected bool         `json:"protected"`
	Key       string       `json:"key,omitempty"`
	ChatGPT   *chatGPTView `json:"chatgpt,omitempty"`
	Problem   string       `json:"problem,omitempty"`
}

type chatGPTView struct {
	Tier    string `json:"tier,omitempty"`
	Ready   bool   `json:"ready"`
	Refused bool   `json:"refused,omitempty"`
}

func (cmd *HostStatusCommand) Execute([]string) error {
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

	v := hostStatusView{
		Connection: hostConnectionView{Name: cfg.Name},
		Protection: hostProtectionView{UnprotectedAllowedAt: cfg.UnprotectedAllowedAt, FullAccessAllowedAt: cfg.FullAccessAllowedAt},
		Folders:    make([]folderView, 0, len(cfg.Folders)),
		Runs:       []hoststate.StatusRun{},
	}
	for _, f := range cfg.Folders {
		v.Folders = append(v.Folders, newFolderView(f))
	}

	cred, err := dir.Store().Load()
	switch {
	case err == nil:
		v.Connection.Connected, v.Connection.Server = true, cred.Server
	case !errors.Is(err, credentials.ErrNotLoggedIn):
		return err
	}

	st, stErr := dir.LoadStatus()
	if stErr == nil {
		v.Connection.Host = st.Host
	}
	if v.Service.Running = hostRunning(dir); v.Service.Running && stErr == nil {
		v.Service.State, v.Service.PID, v.Service.Since = st.State, st.PID, &st.StartedAt
		v.LastSyncAt, v.LastError = st.LastSyncAt, st.LastError
		v.Runs = append(v.Runs, st.Runs...)
	}
	v.UpdateRequired = updateRequired(dir, cmd.Version)
	cmd.serviceState(&v.Service)
	rts := cmd.newHost(dir).Detect(cmd.Ctx)
	v.Protection.Evaluation = cmd.protectionState(dir, cfg.Protection, 0, rts)
	v.Protection.Protected = v.Protection.State == hoststate.ProtectionOn
	v.Programs = programViews(rts, v.Protection.Runtimes)

	p := cmd.printer()
	if p.json {
		return p.printJSON(v)
	}
	return printHostStatus(p, v)
}

func (cmd *HostStatusCommand) serviceState(v *hostServiceView) {
	svc, err := cmd.service()
	if err == nil {
		v.Installed, _, err = svc.State(cmd.Ctx)
	}
	if err != nil {
		cmd.printer().info("warning: could not read the login service: %v", err)
	}
}

func programViews(rts []runtimes.Detected, prot []hoststate.RuntimeProtection) []programView {
	out := make([]programView, 0, len(rts))
	for _, d := range rts {
		adapter := d.Via
		if !d.Runnable() || adapter == "" {
			adapter = "missing"
		}
		protected := slices.ContainsFunc(prot, func(rp hoststate.RuntimeProtection) bool {
			return rp.ID == d.Spec.ID && rp.Protected
		})
		out = append(out, programView{
			ID: d.Spec.ID, Name: d.Spec.Name, Version: d.Version, SignedIn: d.SignedIn, Adapter: adapter,
			Protected: protected, Key: string(d.Key), ChatGPT: chatGPTState(d), Problem: d.Problem,
		})
	}
	return out
}

func chatGPTState(d runtimes.Detected) *chatGPTView {
	if d.ChatGPT == nil {
		return nil
	}

	ways := d.Ways()
	way := ways[slices.IndexFunc(ways, func(w runtimes.Way) bool { return w.Payment == runtimes.PaymentChatGPT })]
	tier, _ := d.ChatGPT.Identity()
	return &chatGPTView{Tier: tier, Ready: way.Ready, Refused: way.Refused}
}

func printHostStatus(p printer, v hostStatusView) error {
	var b strings.Builder
	line := func(label, value string) { fmt.Fprintf(&b, "%-12s%s\n", label, clean(value)) }

	line("Computer:", connectionLine(v.Connection))
	line("Host:", serviceLine(v.Service))
	if v.UpdateRequired != nil {
		b.WriteString(clean(updateLine(*v.UpdateRequired)) + "; " + updateHint + "\n")
	}
	if v.Service.Running {
		sync := "not yet"
		if v.LastSyncAt != nil {
			sync = v.LastSyncAt.Local().Format(timeLayout)
		}
		line("Last sync:", sync)
	}
	if v.LastError != "" {
		line("Last error:", v.LastError)
	}

	line("Protection:", statusProtectionLine(v.Protection))
	if at := v.Protection.FullAccessAllowedAt; at != nil {
		line("Any file:", fullAccessLine(*at))
	}
	line("Network:", networkLine(v.Protection.Network))
	if _, err := fmt.Fprint(p.out, b.String()); err != nil {
		return err
	}

	if err := section(p, "Folders", "none: add one with `desklet host folder add <path>`", folderRows(v.Folders),
		"LABEL", "PATH", "GIT", "WORKS", "RULES"); err != nil {
		return err
	}
	if err := section(p, "Programs", "none", programRows(v.Programs),
		"PROGRAM", "VERSION", "SIGNED IN", "PROTECTED", "KEY", "CHATGPT PLAN", "ADAPTER", "PROBLEM"); err != nil {
		return err
	}
	return section(p, "Runs", "none", runRows(v.Runs), "RUN", "TASK", "FOLDER", "PROGRAM", "STATE", "SINCE")
}

func statusProtectionLine(v hostProtectionView) string {
	if v.State == hoststate.ProtectionOn {
		return protectionLine(v.Evaluation)
	}
	if at := v.UnprotectedAllowedAt; at != nil {
		return protectionLine(v.Evaluation) + "; unprotected agents run with your full access and take tasks only " +
			"from you, allowed on " + at.Local().Format(timeLayout)
	}
	return protectionLine(v.Evaluation) + "; agents will not start until you run `desklet host allow-unprotected`"
}

func fullAccessLine(at time.Time) string {
	return "agents you set to change any of your files may run without protection, for your tasks only, allowed on " +
		at.Local().Format(timeLayout)
}

func connectionLine(c hostConnectionView) string {
	if !c.Connected {
		return "not connected: run `desklet host connect`"
	}

	s := fmt.Sprintf("%q on %s", c.Name, c.Server)
	if c.Host != nil {
		s = fmt.Sprintf("%q (%s) on %s", c.Host.Name, c.Host.ID, c.Server)
	}
	return s
}

const replacedHint = "another computer is logged in as this one. On the one that shouldn't be, run " +
	"`desklet host reset-identity`, then restart the host on the one that should"

func serviceLine(s hostServiceView) string {
	state := "not running"
	if s.Running {
		state = "running"
		if s.Since != nil {
			state += " since " + s.Since.Local().Format(timeLayout)
		}
		if s.PID > 0 {
			state += " (pid " + strconv.Itoa(s.PID) + ")"
		}
		switch s.State {
		case hoststate.StateNotConnected:
			state += ", waiting for `desklet host connect`"
		case hoststate.StateConnectAgain:
			state += ", connect this computer again: run `desklet host connect`"
		case hoststate.StateReplaced:
			state += ", stopped: " + replacedHint
		}
	}

	if s.Installed {
		return state + "; starts when you log in"
	}
	return state + "; not installed: run `desklet host install` to start it when you log in"
}

func folderRows(fs []folderView) [][]string {
	rows := make([][]string, 0, len(fs))
	for _, f := range fs {
		rules := f.Rules
		if rules == "" {
			rules = "-"
		}
		rows = append(rows, []string{f.Label, f.Path, yesNo(f.Git), works(f.InPlace), rules})
	}
	return rows
}

func programRows(ps []programView) [][]string {
	adapters := map[string]string{runtimes.ViaNative: "built in", runtimes.ViaPath: "PATH", runtimes.ViaInstalled: "installed"}
	rows := make([][]string, 0, len(ps))
	for _, pv := range ps {
		adapter, ok := adapters[pv.Adapter]
		if !ok {
			adapter = pv.Adapter
		}
		key, ok := keyKinds[pv.Key]
		if !ok {
			key = "none"
		}
		rows = append(rows, []string{pv.Name, dash(pv.Version), yesNo(pv.SignedIn), yesNo(pv.Protected), key,
			chatGPTLine(pv.ChatGPT), adapter, dash(pv.Problem)})
	}
	return rows
}

func chatGPTLine(v *chatGPTView) string {
	switch {
	case v == nil:
		return "-"
	case v.Refused:
		return "sign in again"
	case !v.Ready:
		return "none"
	case v.Tier == "":
		return "ready"
	}
	return tierName(v.Tier) + ", ready"
}

func runRows(rs []hoststate.StatusRun) [][]string {
	rows := make([][]string, 0, len(rs))
	for _, r := range rs {
		rows = append(rows, []string{r.Run, r.Task, r.Folder, r.Runtime, r.State, r.StartedAt.Local().Format(timeLayout)})
	}
	return rows
}
