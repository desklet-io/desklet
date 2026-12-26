package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/httpx"
	"github.com/desklet-io/desklet/internal/oauth"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/service"
)

const (
	DefaultServer      = "https://desklet.io"
	defaultShareServer = "https://desklet.page"
	agentAPIPath       = "/api/agent/v1"

	responseHeaderTimeout = 120 * time.Second
)

type Options struct {
	Server    string `long:"server" env:"DESKLET_SERVER" description:"Desklet server URL (default: the login server, else https://desklet.io)"`
	JSON      bool   `long:"json" env:"DESKLET_JSON" description:"force JSON output"`
	ConfigDir string `long:"config-dir" env:"DESKLET_CONFIG_DIR" description:"config folder (default: ~/.config/desklet, or $XDG_CONFIG_HOME/desklet when set)"`
	Debug     bool   `long:"debug" env:"DESKLET_DEBUG" description:"log each request (method, host, path, status, duration) to stderr"`
	Dbg       bool   `long:"dbg" hidden:"yes"`
	Version   bool   `short:"V" long:"version" description:"print the version"`

	Setup   SetupCommand   `command:"setup" description:"set up this computer to run your agents, step by step"`
	Login   LoginCommand   `command:"login" description:"log in to read and add to your desks"`
	Logout  LogoutCommand  `command:"logout" description:"log out and revoke this login; the host stays connected"`
	Desks   DesksCommand   `command:"desks" description:"list the desks this connection can see"`
	Ls      LsCommand      `command:"ls" description:"list the items on a desk"`
	Get     GetCommand     `command:"get" description:"print an item or download its file"`
	Put     PutCommand     `command:"put" description:"upload files or add links"`
	Note    NoteCommand    `command:"note" description:"add a note"`
	Search  SearchCommand  `command:"search" description:"search items by the words in their titles, text and links"`
	Tasks   TasksCommand   `command:"tasks" subcommands-optional:"yes" description:"list, take and finish the tasks given to agents"`
	Status  StatusCommand  `command:"status" description:"set this agent's live status"`
	Receive ReceiveCommand `command:"receive" description:"save the items someone shared with a code or a link"`
	MCP     MCPCommand     `command:"mcp" description:"serve the Desklet tools to an MCP client over stdio"`
	Host    HostCommand    `command:"host" description:"run your agents on this computer"`
	Help    HelpCommand    `command:"help" description:"show the help of a command"`

	VersionCmd VersionCommand    `command:"version" description:"print the version, the commit and the platform"`
	Completion CompletionCommand `command:"completion" description:"print the shell completion script"`
	Man        ManCommand        `command:"man" hidden:"yes" description:"print the man page"`
}

var errSilentExit = errors.New("exit 1, already reported")

type InterruptedError struct{ Signal os.Signal }

func (InterruptedError) Error() string { return "interrupted" }

func (e InterruptedError) ExitCode() int {
	if s, ok := e.Signal.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return 130
}

type Common struct {
	Ctx       context.Context
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	Version   string
	ConfigDir string
	HostDir   string
	Server    string
	JSON      bool
	Log       *slog.Logger

	seams seams
}

type seams struct {
	pollWait    func(ctx context.Context, d time.Duration) error
	specs       []runtimes.Spec
	folderRules func() folders.Rules
	reportWait  time.Duration
	service     func() (*service.Service, error)
	logPoll     time.Duration
	protection  func(*hoststate.Dir) host.Evaluator
	checkStart  func(context.Context, runtimes.Detected) error
	terminal    func() bool
	openURL     func(string) error
	markSaved   func(path string) error
	forge       forge.Forge
	gitFacts    func(ctx context.Context, list []hoststate.Folder) gitView
}

type CommonSetter interface {
	SetCommon(c Common)
}

type CommonHandler struct {
	Common
}

func (h *CommonHandler) SetCommon(c Common) {
	h.Common = c
}

func NewParser(opts *Options, c *Common) *flags.Parser {
	p := flags.NewParser(opts, flags.Default&^flags.PrintErrors)
	p.Name = "desklet"
	p.SubcommandsOptional = true
	p.LongDescription = rootHelp
	p.Find("mcp").LongDescription = mcpHelp
	p.Find("host").Find("reset-identity").LongDescription = resetIdentityHelp
	p.Find("host").Find("protection").Find("network").LongDescription = networkHelp
	read := p.Find("host").Find("protection").Find("read")
	read.LongDescription, read.Find("add").LongDescription = readHelp, readAddHelp
	describeCommands(p.Commands())
	if runtime.GOOS == "windows" {
		p.Find("host").FindOptionByLongName("host-dir").Description = `the host directory (default: %LocalAppData%\Desklet\host)`
	}
	for _, g := range p.Groups() {
		if g.ShortDescription == "Application Options" {
			g.ShortDescription = "Global Options"
		}
	}
	p.CommandHandler = func(cmd flags.Commander, args []string) error {
		c.apply(opts)
		if cmd == nil && len(args) > 0 {
			return unknownCommand(p, p.Command, args[0])
		}
		if opts.Version {
			return c.printVersion()
		}
		if cmd == nil {
			return &flags.Error{Type: flags.ErrCommandRequired, Message: "a command is required: " + commandList(p.Command)}
		}
		if s, ok := cmd.(CommonSetter); ok {
			s.SetCommon(*c)
		}
		if tasksListFlagsOnSubcommand(p) {
			return usageError("--state, --queue and --limit apply only to `desklet tasks`")
		}
		if len(args) > 0 {
			if active := activeCommand(p); len(active.Commands()) > 0 {
				return unknownCommand(p, active, args[0])
			}
			return usageError("unexpected argument %q", args[0])
		}
		return cmd.Execute(args)
	}
	return p
}

func (c *Common) printVersion() error {
	_, err := fmt.Fprintf(c.Stdout, "desklet %s\n", c.Version)
	return err
}

func commandList(cmd *flags.Command) string {
	var names []string
	for _, sub := range cmd.Commands() {
		if !sub.Hidden {
			names = append(names, sub.Name)
		}
	}
	slices.Sort(names)
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

func tasksListFlagsOnSubcommand(p *flags.Parser) bool {
	tasks := p.Find("tasks")
	if tasks == nil || tasks.Active == nil {
		return false
	}

	for _, o := range tasks.Options() {
		if o.IsSet() && !o.IsSetDefault() {
			return true
		}
	}
	return false
}

func activeCommand(p *flags.Parser) *flags.Command {
	cmd := p.Command
	for cmd.Active != nil {
		cmd = cmd.Active
	}
	return cmd
}

func commandPath(p *flags.Parser, cmd *flags.Command) string {
	path := []string{p.Name}
	for c := p.Active; c != nil && cmd != p.Command; c = c.Active {
		path = append(path, c.Name)
		if c == cmd {
			break
		}
	}
	return strings.Join(path, " ")
}

var deleteWords = []string{"rm", "del", "delete", "remove"}

func unknownCommand(p *flags.Parser, cmd *flags.Command, name string) error {
	return unknownCommandIn(commandPath(p, cmd), cmd, cmd == p.Command, name)
}

func unknownCommandIn(path string, cmd *flags.Command, root bool, name string) error {
	var choices []string
	for _, sub := range cmd.Commands() {
		if !sub.Hidden {
			choices = append(choices, sub.Name)
		}
	}

	msg := fmt.Sprintf("unknown command %q", name)
	if !root {
		msg += " for `" + path + "`"
	}

	switch s := suggest(name, choices); {
	case root && slices.Contains(deleteWords, name):
		msg += ", desklet never deletes: delete items in the Desklet app"
	case s != "":
		msg += fmt.Sprintf(", did you mean %q?", s)
	}
	return &flags.Error{Type: flags.ErrUnknownCommand, Message: msg}
}

func suggest(name string, choices []string) string {
	best, bestDist := "", 3
	for _, c := range choices {
		if d := levenshtein(name, c); d < bestDist && d < len(name) {
			best, bestDist = c, d
		}
	}
	if best != "" {
		return best
	}

	var prefixed []string
	for _, c := range choices {
		if name != "" && strings.HasPrefix(c, name) {
			prefixed = append(prefixed, c)
		}
	}
	if len(prefixed) == 1 {
		return prefixed[0]
	}
	return ""
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, version string) int {
	// the sandbox runs desklet as its init, so the agent's argv must never reach go-flags
	if len(args) >= 2 && args[0] == "host" && args[1] == "sandbox-init" {
		return hostSandboxInit(ctx, args[2:], stdin, stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "host" && args[1] == "sandbox-probe" {
		return hostSandboxProbe(ctx, args[2:], stdout, stderr)
	}
	return run(&Common{Ctx: ctx, Stdin: stdin, Stdout: stdout, Stderr: stderr, Version: version, JSON: !isTerminal(stdout)}, args)
}

func run(c *Common, args []string) int {
	var opts Options
	p := NewParser(&opts, c)
	_, err := p.ParseArgs(args)
	if err == nil {
		return 0
	}

	if help, ok := errors.AsType[*helpRequest](err); ok {
		if v, ok := checkHelpPath(p, help.path); !ok {
			writeError(c.printer(), v)
			return 2
		}
		return run(c, append(help.path, "--help"))
	}

	if flagsErr, ok := errors.AsType[*flags.Error](err); ok {
		if flagsErr.Type == flags.ErrHelp {
			writeHelp(c.Stdout, p)
			_, _ = fmt.Fprintln(c.Stdout)
			_ = writeExamples(c.Stdout, activePath(p))
			_, _ = io.WriteString(c.Stdout, helpTails[activePath(p)])
			return 0
		}
		if opts.Version && (flagsErr.Type == flags.ErrRequired || flagsErr.Type == flags.ErrCommandRequired) {
			_ = c.printVersion()
			return 0
		}
		c.JSON = c.JSON || opts.JSON
		if flagsErr.Type == flags.ErrCommandRequired && !c.JSON {
			writeHelp(c.Stderr, p)
			return 2
		}
		writeError(c.printer(), usageView(p, flagsErr))
		return 2
	}

	if ie, ok := errors.AsType[InterruptedError](context.Cause(c.Ctx)); ok {
		writeError(c.printer(), errorView{Message: ie.Error()})
		return ie.ExitCode()
	}

	if errors.Is(err, errSilentExit) {
		return 1
	}
	renderError(c.printer(), err)
	return 1
}

func (c *Common) apply(opts *Options) {
	c.Server = opts.Server
	c.ConfigDir = opts.ConfigDir
	c.HostDir = opts.Host.Dir
	c.JSON = c.JSON || opts.JSON
	if opts.Debug || opts.Dbg {
		c.Log = slog.New(slog.NewTextHandler(c.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
}

func (c Common) logger() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

func (c Common) printer() printer {
	return printer{out: c.Stdout, err: c.Stderr, json: c.JSON}
}

func (c Common) markSaved(path string) {
	mark := c.seams.markSaved
	if mark == nil {
		mark = markDownloaded
	}
	if err := mark(path); err != nil {
		c.printer().info("warning: could not mark %s as downloaded: %v", path, err)
	}
}

func (c Common) userAgent() string {
	return fmt.Sprintf("desklet-cli/%s (%s; %s)", c.Version, runtime.GOOS, runtime.GOARCH)
}

func (c Common) HTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: httpx.NoRedirect,
		Transport:     &logTransport{base: transport(), userAgent: c.userAgent(), log: c.logger()},
	}
}

func transport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = responseHeaderTimeout
	return t
}

type logTransport struct {
	base      http.RoundTripper
	userAgent string
	log       *slog.Logger
}

func (t *logTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", t.userAgent)
	}
	start := time.Now()
	resp, err := t.base.RoundTrip(r)
	duration := time.Since(start).Round(time.Millisecond)
	if err != nil {
		t.log.Debug("request failed", "method", r.Method, "host", r.URL.Host, "path", r.URL.Path, "duration", duration)
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, &reachError{origin: r.URL.Scheme + "://" + r.URL.Host, err: err}
	}
	t.log.Debug("request", "method", r.Method, "host", r.URL.Host, "path", r.URL.Path,
		"status", resp.StatusCode, "duration", duration)
	return resp, nil
}

func (c Common) store() (*credentials.Store, error) {
	dir := c.ConfigDir
	if dir == "" {
		var err error
		if dir, err = credentials.DefaultDir(); err != nil {
			return nil, err
		}
	}
	return credentials.NewStore(dir), nil
}

type serverMismatchError struct {
	loggedIn, wanted string
}

func (e *serverMismatchError) Error() string {
	return fmt.Sprintf("logged in to %s, not %s", e.loggedIn, e.wanted)
}

func (c Common) server(needLogin bool) (string, error) {
	var explicit string
	if c.Server != "" {
		var err error
		if explicit, err = normalizeServer(c.Server); err != nil {
			return "", err
		}
	}
	st, err := c.store()
	if err != nil {
		return "", err
	}
	creds, loadErr := st.Load()
	if needLogin && loadErr != nil {
		return "", loadErr
	}
	if explicit != "" {
		if needLogin && creds.Server != explicit {
			return "", &serverMismatchError{loggedIn: creds.Server, wanted: explicit}
		}
		return explicit, nil
	}
	if loadErr == nil && creds.Server != "" {
		return creds.Server, nil
	}
	return DefaultServer, nil
}

func (c Common) api() (*agentapi.Client, error) {
	srv, err := c.server(true)
	if err != nil {
		return nil, err
	}
	st, err := c.store()
	if err != nil {
		return nil, err
	}
	hc := c.HTTPClient()
	p := c.printer()
	return agentapi.New(agentapi.Opts{
		BaseURL: srv + agentAPIPath,
		Tokens:  credentials.NewTokenSource(credentials.TokenSourceOpts{Server: srv, Store: st, Refresher: c.oauthClient(srv)}),
		HTTP:    hc,
		Sleep:   c.seams.pollWait,
		OnWait: func(d time.Duration, reason string) {
			p.info("%s, retrying in %s", reason, d.Round(time.Second))
		},
	}), nil
}

func (c Common) oauthClient(server string) *oauth.Client {
	return oauth.New(oauth.Opts{BaseURL: server, HTTP: c.HTTPClient(), Wait: c.seams.pollWait})
}

func normalizeServer(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", usageError("invalid server %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme != "http" && scheme != "https":
		return "", usageError("invalid server %q: the scheme must be http or https", raw)
	case u.Host == "" || u.User != nil:
		return "", usageError("invalid server %q: a host is required", raw)
	case u.Path != "" && u.Path != "/", u.RawQuery != "", u.ForceQuery, u.Fragment != "":
		return "", usageError("invalid server %q: no path, query or fragment allowed", raw)
	case scheme == "http" && !agentapi.Loopback(u.Hostname()):
		return "", usageError("invalid server %q: use https (http only for localhost)", raw)
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

func resolveDesk(ctx context.Context, api *agentapi.Client, ref string) (string, error) {
	if strings.HasPrefix(ref, "dsk_") {
		return ref, nil
	}
	list, err := api.Desks(ctx)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(list.Desks))
	for _, d := range list.Desks {
		if strings.EqualFold(d.Name, ref) {
			return d.ID, nil
		}
		names = append(names, fmt.Sprintf("%q", d.Name))
	}
	if len(names) == 0 {
		return "", fmt.Errorf("no desk named %q: this connection sees no desks", ref)
	}
	return "", fmt.Errorf("no desk named %q, the desks are %s", ref, strings.Join(names, ", "))
}

func inboxDesk(ctx context.Context, api *agentapi.Client) (agentapi.Desk, error) {
	list, err := api.Desks(ctx)
	if err != nil {
		return agentapi.Desk{}, err
	}
	for _, d := range list.Desks {
		if d.Inbox {
			return d, nil
		}
	}
	return agentapi.Desk{}, errors.New("this connection has no inbox: name a desk")
}
