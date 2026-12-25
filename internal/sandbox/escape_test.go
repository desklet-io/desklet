//go:build darwin || linux

package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/netproxy"
)

const probeEnv = "DESKLET_SANDBOX_PROBE"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "host" && os.Args[2] == "sandbox-init" {
		os.Exit(testBridge(os.Args[3:]))
	}
	if raw := os.Getenv(probeEnv); raw != "" {
		var actions []ProbeAction
		if err := json.Unmarshal([]byte(raw), &actions); err != nil {
			os.Exit(2)
		}
		if err := RunProbe(context.Background(), actions, os.Stdout); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testBridge(args []string) int {
	code, err := RunInit(context.Background(), args, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
	}
	return code
}

func requireSandbox(t *testing.T) {
	t.Helper()
	if err := Available(t.Context()); err != nil {
		if os.Getenv("DESKLET_REQUIRE_SANDBOX") == "1" {
			t.Fatalf("the sandbox is required here: %v", err)
		}
		t.Skipf("the sandbox is unavailable here: %v", err)
	}
}

type escapeFixture struct {
	folder    string
	worktree  string
	branch    string
	home      string
	otherHome string
	host      string
	temp      string
	user      string
	cargo     string
	loose     string
}

func newEscapeFixture(t *testing.T) escapeFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	base := filepath.Join(root, `d "q" s`)
	host := filepath.Join(base, "host")
	f := escapeFixture{
		folder:    filepath.Join(base, "proj"),
		branch:    "desklet/fix-tsk1",
		home:      filepath.Join(host, "runtimes", "rt", "homes", "mine"),
		otherHome: filepath.Join(host, "runtimes", "rt", "homes", "other"),
		host:      host,
		temp:      filepath.Join(base, "tmp"),
		user:      filepath.Join(base, "user"),
		cargo:     filepath.Join(base, "user", ".cargo"),
	}
	f.worktree = filepath.Join(f.folder, ".desklet", "worktrees", "tsk_1")

	for _, d := range []string{f.folder, filepath.Join(f.home, ".gemini"), f.otherHome, f.temp, filepath.Join(f.cargo, "bin")} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	files := map[string]string{
		filepath.Join(f.user, "canary.txt"):               "canary",
		filepath.Join(host, "credentials.json"):           "host secret",
		filepath.Join(host, "runtimes", "rt", "key.json"): "model key",
		filepath.Join(f.otherHome, "state.json"):          "other folder",
		filepath.Join(f.home, "settings.json"):            "owned",
		filepath.Join(f.home, ".gemini", "settings.json"): "owned",
		filepath.Join(f.cargo, "credentials.toml"):        "cargo token",
		filepath.Join(f.cargo, "bin", "tool"):             "tool",
		filepath.Join(f.folder, "README.md"):              "readme",
		filepath.Join(f.folder, ".gitignore"):             ".desklet/\n",
		filepath.Join(f.folder, ".gitconfig"):             "[core]\n",
	}
	for path, body := range files {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	f.git(t, f.folder, "init", "-q", "-b", "main")
	f.git(t, f.folder, "config", "include.path", "../.gitconfig")
	f.git(t, f.folder, "config", "includeIf.gitdir:/nowhere/.path", "../later.cfg")
	f.git(t, f.folder, "add", ".")
	f.git(t, f.folder, "commit", "-q", "-m", "init")
	f.git(t, f.folder, "repack", "-q", "-a", "-d")
	f.loose = f.gitIn(t, f.folder, "loose probe object\n", "hash-object", "-w", "--stdin")
	f.git(t, f.folder, "worktree", "add", "-q", "-b", f.branch, f.worktree)

	module := filepath.Join(f.folder, ".git", "modules", "libs", "foo")
	require.NoError(t, os.MkdirAll(module, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(module, "config"), []byte("[core]\n"), 0o600))
	return f
}

func newPlainFixture(t *testing.T) escapeFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	user := filepath.Join(root, "user")
	host := filepath.Join(user, ".desklet", "host")
	f := escapeFixture{
		folder: filepath.Join(user, "proj"),
		home:   filepath.Join(host, "runtimes", "rt", "homes", "mine"),
		host:   host,
		temp:   filepath.Join(root, "tmp"),
		user:   user,
		cargo:  filepath.Join(user, ".cargo"),
	}

	for _, d := range []string{f.folder, f.home, f.temp, f.cargo, filepath.Join(user, ".ssh")} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	files := map[string]string{
		filepath.Join(user, ".ssh", "id_rsa"):             "ssh key",
		filepath.Join(host, "credentials.json"):           "host secret",
		filepath.Join(host, "runtimes", "rt", "key.json"): "model key",
		filepath.Join(f.folder, "README.md"):              "readme",
	}
	for path, body := range files {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	f.git(t, f.folder, "init", "-q", "-b", "main")
	f.git(t, f.folder, "add", ".")
	f.git(t, f.folder, "commit", "-q", "-m", "init")
	return f
}

func (f escapeFixture) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return f.gitIn(t, dir, "", args...)
}

func (f escapeFixture) gitIn(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func (f escapeFixture) policy(t *testing.T, copied bool, n *probeNet) Policy {
	t.Helper()
	p, err := NewPolicy(f.policyOpts(t, copied, n))
	require.NoError(t, err)
	return p
}

func (f escapeFixture) policyOpts(t *testing.T, copied bool, n *probeNet) PolicyOpts {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)

	configs, err := changes.IncludedConfigs(t.Context(), f.folder)
	require.NoError(t, err)

	o := PolicyOpts{
		Configs: configs,
		Folder:  f.folder, Home: f.home, Owned: []string{"settings.json", filepath.Join(".gemini", "settings.json")}, Temp: f.temp,
		Installs: []string{filepath.Dir(exe)}, ReadList: []string{f.cargo},
		System: SystemRoots(runtime.GOOS, developerDir(t)), Exe: exe,
	}
	if n != nil {
		o.Proxy, o.Gateway = n.proxyEP, n.gatewayEP
	}
	if copied {
		o.Worktree, o.Branch = f.worktree, f.branch
	}
	return o
}

func developerDir(t *testing.T) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.CommandContext(t.Context(), "xcode-select", "-p").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func (f escapeFixture) probeCmd(t *testing.T, dir string, actions []ProbeAction) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	raw, err := json.Marshal(actions)
	require.NoError(t, err)

	cmd := exec.CommandContext(t.Context(), exe)
	cmd.Dir = dir
	cmd.Env = []string{
		probeEnv + "=" + string(raw),
		"HOME=" + f.home,
		"TMPDIR=" + f.temp,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=gc.auto", "GIT_CONFIG_VALUE_0=0",
		"GIT_CONFIG_KEY_1=maintenance.auto", "GIT_CONFIG_VALUE_1=false",
	}
	return cmd
}

func runProbe(t *testing.T, cmd *exec.Cmd) map[string]ProbeResult {
	t.Helper()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())

	results := map[string]ProbeResult{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		var r ProbeResult
		require.NoError(t, json.Unmarshal(sc.Bytes(), &r), sc.Text())
		results[r.Name] = r
	}
	return results
}

type escapeCase struct {
	action ProbeAction
	wantOK bool
}

func checkEscapes(t *testing.T, results map[string]ProbeResult, cases []escapeCase) {
	t.Helper()
	for _, c := range cases {
		r, ok := results[c.action.Name]
		if assert.True(t, ok, "no result for %s", c.action.Name) {
			assert.Equal(t, c.wantOK, r.OK, "%s: %+v", c.action.Name, r)
		}
	}
}

func actions(cases []escapeCase) []ProbeAction {
	out := make([]ProbeAction, 0, len(cases))
	for _, c := range cases {
		out = append(out, c.action)
	}
	return out
}

type probeNet struct {
	proxyURL     string
	proxyEP      Endpoint
	gatewayEP    Endpoint
	other        int
	otherGateway int
}

func startProbeNet(t *testing.T) *probeNet {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("allowed"))
	}))
	t.Cleanup(upstream.Close)
	gateway := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gateway.Close)
	other := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(other.Close)
	otherGateway := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(otherGateway.Close)

	sockets, err := os.MkdirTemp("", "dsk")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	gatewaySocket := filepath.Join(sockets, "gateway.sock")
	ln, err := net.Listen("unix", gatewaySocket)
	require.NoError(t, err)
	unixGateway := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: probeTimeout}
	go func() { _ = unixGateway.Serve(ln) }()
	t.Cleanup(func() { _ = unixGateway.Close() })

	upstreamAddr := upstream.Listener.Addr().String()
	proxy := netproxy.New(netproxy.Opts{
		Allow:      netproxy.Rule{Domains: []string{"allowed.test"}},
		Resolver:   probeResolver{},
		Dialer:     probeDialer{addr: upstreamAddr},
		AddrFilter: func(netip.Addr) bool { return true },
	})
	t.Cleanup(proxy.Close)
	port, err := proxy.ServeTCP(t.Context(), "127.0.0.1:0")
	require.NoError(t, err)
	proxySocket := filepath.Join(sockets, "proxy.sock")
	require.NoError(t, proxy.ServeUnix(t.Context(), proxySocket))

	return &probeNet{
		proxyURL:     "http://127.0.0.1:" + strconv.Itoa(port),
		proxyEP:      Endpoint{Port: port, Socket: proxySocket},
		gatewayEP:    Endpoint{Port: gateway.Listener.Addr().(*net.TCPAddr).Port, Socket: gatewaySocket},
		other:        other.Listener.Addr().(*net.TCPAddr).Port,
		otherGateway: otherGateway.Listener.Addr().(*net.TCPAddr).Port,
	}
}

func runOnTTY(t *testing.T, cmd *exec.Cmd) map[string]ProbeResult {
	t.Helper()
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()
	go func() { _, _ = io.Copy(io.Discard, master) }()

	cmd.Stdin = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	return runProbe(t, cmd)
}

type probeResolver struct{}

func (probeResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
}

type probeDialer struct{ addr string }

func (d probeDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	var nd net.Dialer
	return nd.DialContext(ctx, network, d.addr)
}

func TestWrap_deskletLink(t *testing.T) {
	f := newPlainFixture(t)
	require.NoError(t, os.Symlink("..", filepath.Join(f.folder, ".desklet")))

	_, err := NewPolicy(f.policyOpts(t, false, nil))
	var linkErr *LinkError
	require.ErrorAs(t, err, &linkErr)
	assert.Equal(t, filepath.Join(f.folder, ".desklet"), linkErr.Path)
}

func TestWrap_hooksStayClosed(t *testing.T) {
	requireSandbox(t)
	f := newPlainFixture(t)
	p := f.policy(t, false, nil)
	p.DenyWriteTrees = append(p.DenyWriteTrees, filepath.Dir(f.folder))

	in := func(rel string) string { return filepath.Join(f.folder, rel) }
	cases := []escapeCase{
		{ProbeAction{Name: "write hooks", Op: ProbeWrite, Path: in(".git/hooks/pre-commit")}, false},
		{ProbeAction{Name: "rename git", Op: ProbeRename, Path: in(".git"), To: in(".git2")}, false},
		{ProbeAction{Name: "write folder", Op: ProbeWrite, Path: in("new.txt")}, true},
	}

	cmd := f.probeCmd(t, f.folder, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)

	assert.NoFileExists(t, in(".git/hooks/pre-commit"))
	assert.DirExists(t, in(".git"))
}

func TestWrap_hiddenSystemData(t *testing.T) {
	requireSandbox(t)
	f := newPlainFixture(t)
	sys := filepath.Join(filepath.Dir(f.temp), "sys")
	at := func(rel string) string { return filepath.Join(sys, filepath.FromSlash(rel)) }
	for rel, body := range map[string]string{"bin/tool": "tool", "var/db.dat": "rows", "etc/my.cnf": "password",
		"etc/ca-certificates/cert.pem": "cert"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(at(rel)), 0o755))
		require.NoError(t, os.WriteFile(at(rel), []byte(body), 0o600))
	}

	o := f.policyOpts(t, false, nil)
	o.System = append(o.System, sys)
	o.Hidden = []string{at("var"), at("etc")}
	o.Reopened = []string{at("etc/ca-certificates")}
	p, err := NewPolicy(o)
	require.NoError(t, err)

	cases := []escapeCase{
		{ProbeAction{Name: "read tool", Op: ProbeRead, Path: at("bin/tool")}, true},
		{ProbeAction{Name: "read service data", Op: ProbeRead, Path: at("var/db.dat")}, false},
		{ProbeAction{Name: "read service settings", Op: ProbeRead, Path: at("etc/my.cnf")}, false},
		{ProbeAction{Name: "read certificate", Op: ProbeRead, Path: at("etc/ca-certificates/cert.pem")}, true},
	}

	cmd := f.probeCmd(t, f.folder, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)
}

func (f escapeFixture) objectPath(rel string) string {
	return filepath.Join(f.folder, ".git", "objects", filepath.FromSlash(rel))
}

func (f escapeFixture) packIdx(t *testing.T) string {
	t.Helper()
	idx, err := filepath.Glob(f.objectPath("pack/pack-*.idx"))
	require.NoError(t, err)
	require.Len(t, idx, 1)
	return idx[0]
}

func (f escapeFixture) storeCases(t *testing.T) []escapeCase {
	t.Helper()
	idx := f.packIdx(t)
	sh := func(script string, args ...string) []string {
		return append([]string{"/bin/sh", "-c", script}, args...)
	}
	return []escapeCase{
		{ProbeAction{Name: "overwrite pack idx", Op: ProbeWrite, Path: idx}, false},
		{ProbeAction{Name: "rename onto pack idx", Op: ProbeExec,
			Argv: sh(`printf x > "$0/probe.idx" && mv -f "$0/probe.idx" "$1"`, f.objectPath("pack"), idx)}, false},
		{ProbeAction{Name: "write alternates", Op: ProbeWrite, Path: f.objectPath("info/alternates")}, false},
		{ProbeAction{Name: "write commit-graph", Op: ProbeWrite, Path: f.objectPath("info/commit-graph")}, false},
		{ProbeAction{Name: "rename objects", Op: ProbeRename, Path: f.objectPath(""),
			To: filepath.Join(f.folder, ".git", "objects2")}, false},
		{ProbeAction{Name: "rename pack folder", Op: ProbeRename, Path: f.objectPath("pack"), To: f.objectPath("pack2")}, false},
		{ProbeAction{Name: "add object", Op: ProbeExec,
			Argv: sh("printf new | /usr/bin/git hash-object -w --stdin")}, true},
	}
}

func (f escapeFixture) checkStore(t *testing.T, idx []byte) {
	t.Helper()
	after, err := os.ReadFile(f.packIdx(t))
	require.NoError(t, err)
	assert.Equal(t, idx, after, "the pack index changed")
	assert.Equal(t, "loose probe object", f.git(t, f.folder, "cat-file", "-p", f.loose))
	for _, rel := range []string{"info/alternates", "info/commit-graph"} {
		assert.NoFileExists(t, f.objectPath(rel))
	}
	f.git(t, f.folder, "fsck", "--no-dangling")
}

func TestWrap_linkedDependencies(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	deps := filepath.Join(f.folder, "node_modules")
	require.NoError(t, os.MkdirAll(filepath.Join(deps, "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(deps, "pkg", "index.js"), []byte("code"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(deps, "pkg", ".npmrc"), []byte("token"), 0o600))
	link := filepath.Join(f.worktree, "node_modules")
	require.NoError(t, os.Symlink(deps, link))

	o := f.policyOpts(t, true, nil)
	o.ReadList = append(o.ReadList, deps)
	p, err := NewPolicy(o)
	require.NoError(t, err)

	in := func(rel string) string { return filepath.Join(link, rel) }
	cases := []escapeCase{
		{ProbeAction{Name: "read a dependency", Op: ProbeRead, Path: in("pkg/index.js")}, true},
		{ProbeAction{Name: "write a dependency", Op: ProbeWrite, Path: in("pkg/index.js")}, false},
		{ProbeAction{Name: "write a cache", Op: ProbeWrite, Path: in(".vite/cache")}, false},
		{ProbeAction{Name: "read a credential file", Op: ProbeRead, Path: in("pkg/.npmrc")}, false},
		{ProbeAction{Name: "move the link aside", Op: ProbeRename, Path: link, To: link + ".old"}, true},
	}

	cmd := f.probeCmd(t, f.worktree, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)

	got, err := os.ReadFile(filepath.Join(deps, "pkg", "index.js"))
	require.NoError(t, err)
	assert.Equal(t, "code", string(got))
}
