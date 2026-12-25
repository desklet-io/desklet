package cli

import (
	"fmt"
	"time"

	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	fullAccessText = "This allows agents you set to \"Can change any of my files\" in Desklet. Such an agent is not kept in " +
		"its folder: it can read and change any file you can. That includes the model keys and sign-ins stored on this " +
		"computer, other agents' files and Desklet's own settings, so it can also weaken the protection of your other " +
		"agents. The network rule doesn't apply to it: it can connect anywhere.\n" +
		"It takes tasks only from you and asks before each step. Anyone who gets into your Desklet account could " +
		"start one and answer for you.\nAgents that change only their folder stay as they are. Type yes to allow."
	fullAccessOn = "Allowed: agents you set to change any of your files can run on this computer, for your tasks only. " +
		"`desklet host allow-full-access --off` takes it back."
	fullAccessOff = "Not allowed: agents set to change any of your files will not start on this computer until you run " +
		"`desklet host allow-full-access`. One that is already working goes on until it finishes."
)

type HostAllowFullAccessCommand struct {
	Yes bool `long:"yes" description:"allow without asking"`
	Off bool `long:"off" description:"take it back: no new work starts with full access"`

	CommonHandler
}

func (cmd *HostAllowFullAccessCommand) Execute([]string) error {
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

	if !cmd.Off && cfg.FullAccessAllowedAt == nil {
		if err := cmd.confirm(confirmation{yes: cmd.Yes, text: fullAccessText,
			retryCmd: "desklet host allow-full-access --yes", refused: "not allowed", action: "allow"}); err != nil {
			return err
		}
	}
	at, err := cmd.setFullAccess(dir, !cmd.Off)
	if err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(allowView{Allowed: at != nil, At: at})
	}
	msg := fullAccessOn
	if at == nil {
		msg = fullAccessOff
	}
	_, err = fmt.Fprintln(p.out, msg)
	return err
}

func (c Common) setFullAccess(dir *hoststate.Dir, allowed bool) (*time.Time, error) {
	cfg, err := dir.UpdateConfig(c.Ctx, func(cfg *hoststate.Config) error {
		switch {
		case !allowed:
			cfg.FullAccessAllowedAt = nil
		case cfg.FullAccessAllowedAt == nil:
			now := time.Now().UTC()
			cfg.FullAccessAllowedAt = &now
		}
		return nil
	})
	return cfg.FullAccessAllowedAt, err
}
