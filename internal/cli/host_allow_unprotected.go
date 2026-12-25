package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/hoststate"
)

const unprotectedText = "Agents started by Desklet on this computer will run without protection%s: they can read " +
	"and change any file your user can, Desklet's own files on this computer included, not only their folder. " +
	"Unprotected agents take tasks only from you. Type yes to allow."

type HostAllowUnprotectedCommand struct {
	Yes bool `long:"yes" description:"allow without asking"`
	Off bool `long:"off" description:"take it back: agents start only when protected"`

	CommonHandler
}

type allowView struct {
	Allowed bool       `json:"allowed"`
	At      *time.Time `json:"at"`
}

func (cmd *HostAllowUnprotectedCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	var at *time.Time
	if !cmd.Off {
		if at, err = cmd.confirm(dir); err != nil {
			return err
		}
	}

	if _, err := dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		if c.UnprotectedAllowedAt != nil && at != nil {
			at = c.UnprotectedAllowedAt
		}
		c.UnprotectedAllowedAt = at
		return nil
	}); err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(allowView{Allowed: at != nil, At: at})
	}
	msg := "Allowed: unprotected agents on this computer run with your full access and take tasks only from you."
	if at == nil {
		msg = "Not allowed: unprotected agents on this computer will not start until you run " +
			"`desklet host allow-unprotected`."
	}
	_, err = fmt.Fprintln(p.out, msg)
	return err
}

func (cmd *HostAllowUnprotectedCommand) confirm(dir *hoststate.Dir) (*time.Time, error) {
	cfg, err := dir.LoadConfig()
	if err != nil {
		return nil, err
	}
	if cfg.UnprotectedAllowedAt != nil {
		return cfg.UnprotectedAllowedAt, nil
	}

	ev := cmd.protectionState(dir, cfg.Protection, 0, nil)
	reason := ""
	if ev.State != hoststate.ProtectionOn && ev.Reason != "" {
		reason = " (" + lowerFirst(strings.TrimSuffix(ev.Reason, ".")) + ")"
	}
	if err := cmd.Common.confirm(confirmation{yes: cmd.Yes, text: fmt.Sprintf(unprotectedText, reason),
		retryCmd: "desklet host allow-unprotected --yes", refused: "not allowed", action: "allow"}); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	return &now, nil
}
