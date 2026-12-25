package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
)

const revokeTimeout = 20 * time.Second

type LogoutCommand struct {
	CommonHandler
}

func (cmd *LogoutCommand) Execute([]string) error {
	st, err := cmd.store()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Ctx, lockTimeout)
	defer cancel()
	unlock, err := st.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	p := cmd.printer()
	creds, err := st.Load()
	if errors.Is(err, credentials.ErrNotLoggedIn) {
		if p.json {
			return p.printJSON(logoutView{})
		}
		_, err = fmt.Fprintln(p.out, "Not logged in.")
		return err
	}
	if err != nil {
		p.info("warning: removing unreadable credentials: %v", err)
	}

	revoked := false
	if creds.Server != "" && creds.RefreshToken != "" {
		rctx, rcancel := context.WithTimeout(cmd.Ctx, revokeTimeout)
		err := cmd.oauthClient(creds.Server).Revoke(rctx, creds.RefreshToken)
		rcancel()
		if err != nil {
			p.info("warning: could not revoke the connection (%v): remove the connection in Settings → Agents", err)
		} else {
			revoked = true
		}
	}
	if err := st.Delete(); err != nil {
		return err
	}

	if p.json {
		return p.printJSON(logoutView{LoggedOut: true, Revoked: revoked})
	}
	if creds.Server == "" {
		_, err = fmt.Fprintln(p.out, "Logged out.")
		return err
	}
	_, err = fmt.Fprintf(p.out, "Logged out of %s.\n", creds.Server)
	return err
}

type logoutView struct {
	LoggedOut bool `json:"loggedOut"`
	Revoked   bool `json:"revoked"`
}
