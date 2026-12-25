package cli

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/oauth"
)

const (
	hostScope       = "host"
	maxComputerName = 64
)

type HostConnectCommand struct {
	Name      string `long:"name" description:"the name this computer shows in Desklet (default: its host name)"`
	NoBrowser bool   `long:"no-browser" description:"print the link without opening a browser"`
	Force     bool   `long:"force" description:"replace this computer's current connection"`

	CommonHandler

	again string
}

type hostConnectView struct {
	Server    string                `json:"server"`
	Connected bool                  `json:"connected"`
	Host      *hoststate.StatusHost `json:"host"`
}

type hostConnection struct {
	server, name    string
	cfg             hoststate.Config
	own             *hoststate.Folder
	host            *hoststate.StatusHost
	protection      *hoststate.Evaluation
	outdated        bool
	fullAccessReset bool
}

func (cmd *HostConnectCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	conn, err := cmd.connect(dir)
	if err != nil {
		return err
	}

	if p := cmd.printer(); p.json {
		return p.printJSON(hostConnectView{Server: conn.server, Connected: true, Host: conn.host})
	}
	return cmd.printNext(conn)
}

func (cmd *HostConnectCommand) connect(dir *hoststate.Dir) (hostConnection, error) {
	store := dir.Store()
	cfg, err := dir.LoadConfig()
	if err != nil {
		return hostConnection{}, err
	}

	var prev string
	var connectAgain bool
	if status, err := dir.LoadStatus(); err == nil {
		connectAgain = status.State == hoststate.StateConnectAgain
		if status.Host != nil {
			prev = status.Host.ID
		}
	}
	name, err := cmd.computerName(cfg)
	if err != nil {
		return hostConnection{}, err
	}
	old, oldErr := store.Load()
	if oldErr == nil && !cmd.Force && !connectAgain {
		connected := cfg.Name
		if connected == "" {
			connected = host.DefaultName()
		}
		return hostConnection{}, fmt.Errorf("this computer is already connected to %s as %q; run `desklet host connect --force` to "+
			"connect it again", old.Server, connected)
	}
	srv, err := cmd.connectServer(old)
	if err != nil {
		return hostConnection{}, err
	}
	if err := cmd.confirmServer(srv, old.Server); err != nil {
		return hostConnection{}, err
	}

	var reconnect string
	if oldErr == nil && old.Server == srv {
		reconnect = old.Reconnect
	}
	tok, err := cmd.authorizeHost(srv, name, reconnect)
	if err != nil {
		return hostConnection{}, err
	}
	// before the new tokens are saved: a running host picks them up at once
	var fullAccessReset bool
	if !tok.Reconnected {
		if fullAccessReset, err = cmd.resetPermissions(dir); err != nil {
			return hostConnection{}, err
		}
	}
	if err := cmd.replaceCredentials(store, srv, tok); err != nil {
		return hostConnection{}, err
	}

	cfg, err = dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		c.Name = name
		return nil
	})
	if err != nil {
		return hostConnection{}, err
	}
	own, err := cmd.addOwnFolder(dir)
	if err != nil {
		cmd.printer().info("warning: no folder for agents that work only with your desks: %v", err)
	}
	if own != nil {
		cfg.Folders = append(cfg.Folders, *own)
	}
	conn, err := dir.NewConnection()
	if err != nil {
		return hostConnection{}, err
	}

	c := hostConnection{server: srv, name: name, cfg: cfg, own: own, fullAccessReset: fullAccessReset}
	c.host, c.protection, c.outdated = cmd.report(dir, prev, conn.Generation)
	return c, nil
}

func (cmd *HostConnectCommand) resetPermissions(dir *hoststate.Dir) (fullAccessReset bool, err error) {
	conn, err := dir.LoadConnection()
	if err != nil {
		return false, err
	}
	cfg, err := dir.LoadConfig()
	if err != nil {
		return false, err
	}
	// a permission given before the first connection was given for that connection
	if conn.Generation == "" || cfg.UnprotectedAllowedAt == nil && cfg.FullAccessAllowedAt == nil {
		return false, nil
	}

	if _, err := dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		c.UnprotectedAllowedAt, c.FullAccessAllowedAt = nil, nil
		return nil
	}); err != nil {
		return false, err
	}

	p := cmd.printer()
	p.info("This is a new connection, so what you allowed for the previous one no longer applies. To allow it again, run:")
	if cfg.UnprotectedAllowedAt != nil {
		p.info("  desklet host allow-unprotected")
	}
	if cfg.FullAccessAllowedAt != nil {
		p.info("  desklet host allow-full-access")
	}
	return cfg.FullAccessAllowedAt != nil, nil
}

func (cmd *HostConnectCommand) computerName(cfg hoststate.Config) (string, error) {
	name := strings.TrimSpace(cmd.Name)
	switch {
	case cmd.Name != "" && name == "":
		return "", usageError("the name is empty")
	case utf8.RuneCountInString(name) > maxComputerName:
		return "", usageError("the name is longer than %d characters", maxComputerName)
	case name != "":
		return name, nil
	case cfg.Name != "":
		return cfg.Name, nil
	}
	return host.DefaultName(), nil
}

func (cmd *HostConnectCommand) connectServer(old credentials.Credentials) (string, error) {
	if cmd.Server != "" {
		return normalizeServer(cmd.Server)
	}
	if old.Server != "" {
		return old.Server, nil
	}
	return cmd.server(false)
}

func (cmd *HostConnectCommand) confirmServer(srv, current string) error {
	var trusted []string
	if st, err := cmd.store(); err == nil {
		if creds, err := st.Load(); err == nil {
			trusted = append(trusted, creds.Server)
		}
	}
	return cmd.confirmServerChange(serverChange{
		srv: srv, current: current, trusted: trusted, doing: "connecting this computer to",
		ask: "Connect this computer to", command: "desklet host connect", cancelled: "connection cancelled",
	})
}

func (cmd *HostConnectCommand) authorizeHost(srv, name, reconnect string) (oauth.Token, error) {
	again := cmd.again
	if again == "" {
		again = "run `desklet host connect` again"
	}
	tok, err := cmd.authorize(deviceLogin{
		server: srv, scope: hostScope, again: again, reconnect: reconnect, noBrowser: cmd.NoBrowser,
		note: fmt.Sprintf("This computer will show in Desklet as %q.", name),
	})
	if err != nil {
		return oauth.Token{}, err
	}

	if tok.Scope != hostScope {
		if err := cmd.oauthClient(srv).Revoke(cmd.Ctx, tok.RefreshToken); err != nil {
			cmd.printer().info("warning: could not revoke the connection: %v", err)
		}
		return oauth.Token{}, errors.New("this Desklet server does not support computers yet")
	}
	return tok, nil
}

func (cmd *HostConnectCommand) report(dir *hoststate.Dir, prev, gen string) (ref *hoststate.StatusHost,
	prot *hoststate.Evaluation, outdated bool) {
	p := cmd.printer()
	got, prot, err := cmd.newHost(dir).Report(cmd.Ctx)
	if update, ok := errors.AsType[*hostapi.UpdateRequiredError](err); ok {
		cmd.warnUpdate(hoststate.Update{Version: cmd.Version, Minimum: update.Minimum})
		return nil, nil, true
	}
	if err == nil {
		return &got, prot, false
	}
	if !errors.Is(err, hoststate.ErrLocked) {
		p.info("warning: could not report this computer to Desklet (%v); `desklet host run` reports it", hostErr(err))
		return nil, nil, false
	}

	var update *hoststate.Update
	if cmd.waitStatus(dir, connectReportWait, func(st hoststate.Status) bool {
		ref, prot = st.Host, st.Protection
		if u := st.UpdateRequired; u != nil && u.Version == cmd.Version && u.Generation == gen {
			update = u
		}
		return update != nil || ref != nil && ref.ID != prev
	}) {
		if update != nil {
			cmd.warnUpdate(*update)
			return nil, nil, true
		}
		return ref, prot, false
	}
	p.info("warning: the running host has not reported this computer yet; check `desklet host status`")
	return nil, nil, false
}

func (cmd *HostConnectCommand) warnUpdate(u hoststate.Update) {
	cmd.printer().info("warning: %s; %s", updateLine(u), updateHint)
}

func (conn hostConnection) lines() []string {
	lines := []string{fmt.Sprintf("Connected this computer to %s as %q.", clean(conn.server), clean(conn.name))}
	if conn.own != nil {
		lines = append(lines, fmt.Sprintf("Added %s, an empty folder for agents that work only with your desks.",
			clean(displayPath(conn.own.Path))))
	}
	return lines
}

func (cmd *HostConnectCommand) printNext(conn hostConnection) error {
	cfg, prot := conn.cfg, conn.protection
	lines := append(conn.lines(), "", "Next:")
	next := func(command, text string) { lines = append(lines, fmt.Sprintf("  %-38s%s", command, text)) }

	protected := prot == nil || prot.State == hoststate.ProtectionOn
	switch {
	case prot == nil:
		next("desklet host doctor", "check that protection works on this computer")
	case !protected:
		next("desklet host doctor", fmt.Sprintf("not protected (%s): see how to fix it",
			clean(strings.TrimSuffix(prot.Reason, "."))))
		if cfg.UnprotectedAllowedAt == nil {
			next("desklet host allow-unprotected", "or let agents run with your full access; they take tasks only from you")
		}
	}

	if !hasProjectFolder(cfg) {
		next("desklet host folder add <path>", "add a project folder agents may work in")
	}
	if protected {
		next("desklet host login <program> --key", "store the model key of claude-code, codex or gemini")
	} else {
		next("desklet host login <program>", "sign the program in on this computer")
	}
	next("desklet host install", "start the host now and whenever you log in")
	lines = append(lines, "Then add an agent in Desklet: Settings → Agents → Add an agent.")

	_, err := fmt.Fprintln(cmd.printer().out, strings.Join(lines, "\n"))
	return err
}
