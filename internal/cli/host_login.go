package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const maxKeyInput = 4096

type HostLoginCommand struct {
	Args   HostLoginArgs `positional-args:"yes"`
	Key    bool          `long:"key" description:"store the program's model key (or a Claude Code setup token) for protected runs"`
	Remove bool          `long:"remove" description:"with --key: delete the stored key"`

	CommonHandler
}

type HostLoginArgs struct {
	Runtime string   `positional-arg-name:"program" required:"yes" description:"claude-code, codex or gemini"`
	Rest    []string `positional-arg-name:"args" description:"passed to the program's own login, after --"`
}

type hostLoginView struct {
	Runtime  string `json:"runtime"`
	SignedIn bool   `json:"signedIn"`
}

type hostKeyView struct {
	Runtime   string `json:"runtime"`
	Key       string `json:"key"`
	NoCredits bool   `json:"noCredits,omitempty"`
}

func (cmd *HostLoginCommand) Execute([]string) error {
	spec, err := cmd.spec(cmd.Args.Runtime)
	if err != nil {
		return err
	}

	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}
	if cmd.Key || cmd.Remove {
		return cmd.storeKey(dir, spec)
	}

	d, err := cmd.signInProgram(dir, spec, cmd.Args.Rest)
	if err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(hostLoginView{Runtime: spec.ID, SignedIn: d.SignedIn})
	}
	msg := "Signed in to " + spec.Name + "."
	tier, plan := chatGPTPlan(dir, spec)
	if plan {
		msg = fmt.Sprintf("Signed in to %s with your %s; protected runs use it.", spec.Name, planName(tier))
	}
	switch {
	case !d.SignedIn && !plan:
		msg = fmt.Sprintf("Not signed in to %s; run `desklet host login %s` again.", spec.Name, spec.ID)
	case d.Problem != "":
		msg += " It cannot run yet: " + d.Problem + "."
	}
	if !plan && cmd.runsProtected(dir, d) {
		msg += fmt.Sprintf(" Protected runs on this computer do not use this sign-in; "+
			"they use the model key from `desklet host login %s --key`.", spec.ID)
	}
	_, err = fmt.Fprintln(p.out, clean(msg))
	return err
}

func (c Common) spec(id string) (runtimes.Spec, error) {
	specs := c.specs()
	i := slices.IndexFunc(specs, func(s runtimes.Spec) bool { return s.ID == id })
	if i >= 0 {
		return specs[i], nil
	}

	ids := make([]string, 0, len(specs))
	for _, s := range specs {
		ids = append(ids, s.ID)
	}
	return runtimes.Spec{}, usageError("invalid program %q: use %s", id, joinWords(ids, "or"))
}

func (c Common) signInProgram(dir *hoststate.Dir, spec runtimes.Spec, args []string) (runtimes.Detected, error) {
	home, env, err := c.signInHome(dir, spec)
	if err != nil {
		return runtimes.Detected{}, err
	}
	login, err := spec.LoginCommand(c.Ctx, env, home, args)
	if err != nil {
		return runtimes.Detected{}, err
	}

	p := c.printer()
	if err := c.runLogin(dir, spec, login); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			return runtimes.Detected{}, fmt.Errorf("run the %s login: %w", spec.Name, err)
		}
		p.info("warning: the %s login ended with %v", spec.Name, err)
	}

	d := runtimes.Detect(c.Ctx, []runtimes.Spec{spec}, dir, os.Environ())[0]
	markRuntimesChanged(p, dir)
	return d, nil
}

func (c Common) signInPlan(dir *hoststate.Dir, spec runtimes.Spec) error {
	stdin, ok := c.Stdin.(*os.File)
	if !ok || !c.terminal(c.Stdin) {
		return errors.New("no terminal to paste the token in")
	}

	home, env, err := c.signInHome(dir, spec)
	if err != nil {
		return err
	}
	login, err := spec.PlanCommand(c.Ctx, env, home)
	if err != nil {
		return err
	}

	p := c.printer()
	p.info("%s", spec.Plan.Text)
	if err := c.runLogin(dir, spec, login); err != nil {
		return fmt.Errorf("sign in with your %s plan: %w", spec.Name, err)
	}

	for {
		pasted, err := readPasted(c.Ctx, stdin, c.Stderr, "Paste the token it printed (it is not shown) and press Enter: ")
		_, _ = fmt.Fprintln(c.Stderr)
		if err != nil {
			return fmt.Errorf("read the token: %w", err)
		}

		token := strings.Join(strings.Fields(pasted), "")
		if kind, err := spec.KeyKindOf(token); err != nil || kind != spec.Plan.Key {
			p.info("This is not the whole token. It starts with %s: copy all of it and nothing else.",
				spec.KeyPrefixes[spec.Plan.Key])
			continue
		}

		_, _, err = c.saveKey(dir, spec, token)
		if errors.Is(err, gateway.ErrKeyRefused) {
			p.info("%v. Copy the whole token and try again.", err)
			continue
		}
		if err != nil {
			return err
		}
		markRuntimesChanged(p, dir)
		return nil
	}
}

func (c Common) signInHome(dir *hoststate.Dir, spec runtimes.Spec) (home string, env []string, err error) {
	if home, err = dir.RuntimeHome(spec.ID); err != nil {
		return "", nil, err
	}

	writable, err := runtimes.AgentWritable(dir)
	if err != nil {
		c.printer().info("warning: %v", err)
	}
	return home, runtimes.SafeEnv(os.Environ(), writable), nil
}

func chatGPTPlan(dir *hoststate.Dir, spec runtimes.Spec) (tier string, ok bool) {
	if spec.ChatGPT == nil {
		return "", false
	}
	src := runtimes.NewChatGPTSource(runtimes.ChatGPTSourceOpts{Dir: dir, Runtime: spec.ID, ChatGPT: spec.ChatGPT})
	if src.Check() != nil {
		return "", false
	}
	tier, _ = src.Identity()
	return tier, true
}

func planName(tier string) string {
	if tier == "" {
		return "ChatGPT plan"
	}
	return "ChatGPT " + tierName(tier) + " plan"
}

func tierName(tier string) string {
	return strings.ToUpper(tier[:1]) + tier[1:]
}

func (c Common) runLogin(dir *hoststate.Dir, spec runtimes.Spec, login *exec.Cmd) error {
	login.Stdin, login.Stdout, login.Stderr = c.Stdin, c.Stderr, c.Stderr
	if spec.ChatGPT != nil {
		unlock, err := dir.LockChatGPT(c.Ctx, spec.ID)
		if err != nil {
			return err
		}
		defer unlock()
	}
	return login.Run()
}

func (cmd *HostLoginCommand) runsProtected(dir *hoststate.Dir, d runtimes.Detected) bool {
	if d.Spec.Vendor == nil {
		return false
	}

	cfg, err := dir.LoadConfig()
	if err != nil {
		return false
	}
	return runtimeProtected(cmd.protectionState(dir, cfg.Protection, 0, []runtimes.Detected{d}), d.Spec.ID)
}

func (cmd *HostLoginCommand) storeKey(dir *hoststate.Dir, spec runtimes.Spec) error {
	if len(cmd.Args.Rest) > 0 {
		return usageError("--key takes no program arguments")
	}
	if spec.Vendor == nil {
		return fmt.Errorf("%s does not run under protection, so it takes no key here", spec.Name)
	}

	var kind gateway.KeyKind
	noCredits := false
	if cmd.Remove {
		if err := dir.RemoveKey(spec.ID); err != nil {
			return err
		}
	} else {
		var err error
		if kind, noCredits, err = cmd.askKey(dir, spec); err != nil {
			return err
		}
	}

	p := cmd.printer()
	markRuntimesChanged(p, dir)
	if p.json {
		return p.printJSON(hostKeyView{Runtime: spec.ID, Key: string(kind), NoCredits: noCredits})
	}
	msg := fmt.Sprintf("Removed the %s key from this computer.", spec.Name)
	if kind != "" {
		msg = fmt.Sprintf("Stored the %s %s on this computer; protected runs use it.", spec.Name, keyKinds[string(kind)])
	}
	if noCredits {
		msg += "\n\n" + cmd.addCredits(spec)
	}
	_, err := fmt.Fprintln(p.out, msg)
	return err
}

func (c Common) addCredits(spec runtimes.Spec) string {
	page := "Opening %s in your browser."
	if !c.terminal(c.Stdin) || c.open(spec.BillingPage) != nil {
		page = "Open %s in your browser."
	}

	return strings.Join([]string{
		fmt.Sprintf("The key's account has no credits left, so %s cannot work yet.", spec.Name),
		fmt.Sprintf(page, spec.BillingPage),
		"",
		"  Add credits there, then retry the task.",
	}, "\n")
}

func (c Common) askKey(dir *hoststate.Dir, spec runtimes.Spec) (gateway.KeyKind, bool, error) {
	value, err := c.readKey(spec)
	if err != nil {
		return "", false, err
	}
	return c.saveKey(dir, spec, value)
}

func (c Common) saveKey(dir *hoststate.Dir, spec runtimes.Spec, value string) (gateway.KeyKind, bool, error) {
	kind, err := spec.KeyKindOf(value)
	if err != nil {
		return "", false, err
	}

	err = spec.Vendor.CheckKey(c.Ctx, c.HTTPClient(), gateway.Key{Kind: kind, Value: value})
	noCredits := errors.Is(err, gateway.ErrNoCredits)
	if err != nil && !noCredits {
		return "", false, fmt.Errorf("the key is not stored: %w", err)
	}
	if err := spec.SaveKey(dir, kind, value); err != nil {
		return "", false, err
	}
	return kind, noCredits, nil
}

func (c Common) readKey(spec runtimes.Spec) (string, error) {
	if c.terminal(c.Stdin) {
		c.showKeyPage(spec)
		_, _ = fmt.Fprintf(c.Stderr, "Paste the %s key (it is not shown): ", spec.Name)
		f, _ := c.Stdin.(*os.File)
		b, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(c.Stderr)
		if err != nil {
			return "", fmt.Errorf("read the key: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}

	line, err := bufio.NewReader(io.LimitReader(c.Stdin, maxKeyInput)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the key: %w", err)
	}
	if line = strings.TrimSpace(line); line == "" {
		return "", errors.New("no key: pass it on stdin or run the command in a terminal")
	}
	return line, nil
}

func (c Common) showKeyPage(spec runtimes.Spec) {
	if spec.KeyPage == "" {
		return
	}

	page := "Opening %s in your browser.\n"
	if err := c.open(spec.KeyPage); err != nil {
		page = "Open %s in your browser.\n"
	}

	_, _ = fmt.Fprintf(c.Stderr, "Protected runs of %s need %s.\n", spec.Name, spec.KeyText)
	_, _ = fmt.Fprintf(c.Stderr, page, spec.KeyPage)
	_, _ = fmt.Fprint(c.Stderr, "\n  Create a key there and copy it.\n\n")
}
