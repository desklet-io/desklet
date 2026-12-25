package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/credentials"
)

const lockTimeout = 20 * time.Second

type LoginCommand struct {
	NoBrowser bool `long:"no-browser" description:"print the link without opening a browser"`

	CommonHandler
}

func (cmd *LoginCommand) Execute([]string) error {
	srv, err := cmd.server(false)
	if err != nil {
		return err
	}
	if err := cmd.confirmServer(srv); err != nil {
		return err
	}
	st, err := cmd.store()
	if err != nil {
		return err
	}
	tok, err := cmd.authorize(deviceLogin{server: srv, again: "run `desklet login` again", noBrowser: cmd.NoBrowser})
	if err != nil {
		return err
	}
	if err := cmd.replaceCredentials(st, srv, tok); err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(struct {
			Server   string `json:"server"`
			LoggedIn bool   `json:"loggedIn"`
		}{srv, true})
	}
	_, err = fmt.Fprintf(p.out, "Logged in to %s.\n", srv)
	return err
}

func (cmd *LoginCommand) confirmServer(srv string) error {
	var current string
	if st, err := cmd.store(); err == nil {
		if creds, err := st.Load(); err == nil {
			current = creds.Server
		}
	}
	return cmd.confirmServerChange(serverChange{
		srv: srv, current: current, doing: "logging in to", ask: "Log in to", command: "desklet login",
		cancelled: "login cancelled",
	})
}

func saveCredentials(c Common, st *credentials.Store, creds credentials.Credentials) (credentials.Credentials, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Ctx), lockTimeout)
	defer cancel()
	unlock, err := st.Lock(ctx)
	if err != nil {
		return credentials.Credentials{}, err
	}
	defer unlock()
	old, err := st.Load()
	if err != nil && !errors.Is(err, credentials.ErrNotLoggedIn) {
		c.printer().info("warning: replacing unreadable credentials: %v", err)
	}
	if err := st.Save(creds); err != nil {
		return credentials.Credentials{}, err
	}
	return old, nil
}

func (c Common) openBrowser(link, server string) (opened bool) {
	u, err := url.Parse(link)
	if err != nil || !agentapi.SecureURL(u) || u.Host == "" {
		return false
	}
	s, err := url.Parse(server)
	if err != nil || s.Hostname() == "" {
		return false
	}

	host, srvHost := strings.ToLower(u.Hostname()), strings.ToLower(s.Hostname())
	if host != srvHost && !strings.HasSuffix(host, "."+srvHost) {
		return false
	}

	return c.open(link) == nil
}

func (c Common) open(link string) error {
	if c.seams.openURL != nil {
		return c.seams.openURL(link)
	}
	return openURL(link)
}

// xdg-open without a browser starts, then exits with an error; one that found a browser may never exit
const browserWait = 2 * time.Second

func openURL(link string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", link)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		c = exec.Command("xdg-open", link)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("open browser: %w", err)
		}
	case <-time.After(browserWait):
	}
	return nil
}
