package runtimes

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	NPMRegistry      = "registry.npmjs.org"
	installTimeout   = 5 * time.Minute
	maxInstallOutput = 2048
)

//go:embed adapters/*/package.json adapters/*/package-lock.json
var adapterLocks embed.FS

func adapterFiles(a Adapter) (pkg, lock []byte, err error) {
	pkg, err = adapterLocks.ReadFile("adapters/" + a.Bin + "/package.json")
	if err != nil {
		return nil, nil, fmt.Errorf("read the %s package file: %w", a.Bin, err)
	}
	lock, err = adapterLocks.ReadFile("adapters/" + a.Bin + "/package-lock.json")
	if err != nil {
		return nil, nil, fmt.Errorf("read the %s lockfile: %w", a.Bin, err)
	}
	return pkg, lock, nil
}

func AdapterDir(root string, a Adapter) string {
	dir := filepath.Join(root, filepath.FromSlash(a.Package)+"@"+a.Version)
	if _, lock, err := adapterFiles(a); err == nil {
		sum := sha256.Sum256(lock)
		dir += "-" + hex.EncodeToString(sum[:])[:12]
	}
	return dir
}

func adapterMain(dir string, a Adapter) (string, error) {
	pkg := filepath.Join(dir, "node_modules", filepath.FromSlash(a.Package))
	data, err := os.ReadFile(filepath.Join(pkg, "package.json"))
	if err != nil {
		return "", err
	}

	var manifest struct {
		Bin json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", fmt.Errorf("read %s: %w", a.Package, err)
	}
	var bin string
	var bins map[string]string
	if json.Unmarshal(manifest.Bin, &bins) == nil {
		bin = bins[a.Bin]
	} else {
		_ = json.Unmarshal(manifest.Bin, &bin)
	}
	if bin == "" || !filepath.IsLocal(filepath.FromSlash(bin)) {
		return "", fmt.Errorf("%s has no program %s", a.Package, a.Bin)
	}

	main := filepath.Join(pkg, filepath.FromSlash(bin))
	if _, err := os.Stat(main); err != nil {
		return "", err
	}
	return main, nil
}

type Installer struct {
	Dir       *hoststate.Dir
	Env       []string
	Exe       string
	Available func(context.Context) error
	Wrap      func(*exec.Cmd, sandbox.Policy) error
	Log       *slog.Logger
}

type installPlan struct {
	argv   []string
	env    []string
	policy sandbox.PolicyOpts
}

func (in Installer) Install(ctx context.Context, s Spec) error {
	if s.Adapter == nil {
		return nil
	}
	a := *s.Adapter

	writable, err := AgentWritable(in.Dir)
	if err != nil && in.Log != nil {
		in.Log.Warn("read the folders to keep off PATH", "err", err)
	}
	in.Env = SafeEnv(in.Env, writable)

	pkg, lock, err := adapterFiles(a)
	if err != nil {
		return err
	}

	npm, okNpm := lookPath("npm", in.Env)
	node, okNode := lookPath("node", in.Env)
	if !okNpm || !okNode {
		return errors.New(textNeedsNode)
	}

	final := AdapterDir(in.Dir.Adapters(), a)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return fmt.Errorf("create the adapters folder: %w", err)
	}
	if err := os.MkdirAll(in.Dir.NPMCache(), 0o700); err != nil {
		return fmt.Errorf("create the npm cache: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(final), filepath.Base(final)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create the install folder: %w", err)
	}
	defer os.RemoveAll(staging)
	// npm 11.12+ refuses `ci --prefix` through a symlinked path ("Missing: <dir>@ from lock file")
	if staging, err = filepath.EvalSymlinks(staging); err != nil {
		return fmt.Errorf("resolve the install folder: %w", err)
	}
	if err := os.WriteFile(filepath.Join(staging, "package.json"), pkg, 0o600); err != nil {
		return fmt.Errorf("write the adapter package file: %w", err)
	}
	if err := os.WriteFile(filepath.Join(staging, "package-lock.json"), lock, 0o600); err != nil {
		return fmt.Errorf("write the adapter lockfile: %w", err)
	}

	tmp, err := os.MkdirTemp(filepath.Join(in.Dir.Root(), "tmp"), "install-")
	if err != nil {
		return fmt.Errorf("create the install temp folder: %w", err)
	}
	defer os.RemoveAll(tmp)

	plan := in.plan(npm, node, staging, tmp)
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	cmd := proc.Command(ctx, plan.argv[0], plan.argv[1:]...)
	cmd.Dir = tmp
	cmd.WaitDelay = time.Second

	available, wrap := in.Available, in.Wrap
	if available == nil {
		available = sandbox.Available
	}
	if wrap == nil {
		wrap = sandbox.Wrap
	}

	if err := available(ctx); err == nil {
		secret := rand.Text()
		proxy, ep, err := in.startProxy(ctx, tmp, secret)
		if err != nil {
			return err
		}
		defer proxy.Close()

		plan.policy.Proxy = ep
		policy, err := sandbox.NewPolicy(plan.policy)
		if err != nil {
			return err
		}
		cmd.Env = slices.Concat(plan.env, proxyEnv(netproxy.URL(ep.Port, secret)))
		if err := wrap(cmd, policy); err != nil {
			return fmt.Errorf("sandbox the adapter install: %w", err)
		}
	} else {
		cmd.Env = slices.Concat(plan.env, hostProxies(in.Env))
	}

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("install %s@%s: %w: %s", a.Package, a.Version, err, tail(out))
	}
	if _, err := adapterMain(staging, a); err != nil {
		return fmt.Errorf("install %s@%s: %w", a.Package, a.Version, err)
	}

	if err := os.RemoveAll(final); err != nil {
		return fmt.Errorf("replace the adapter: %w", err)
	}
	if err := os.Rename(staging, final); err != nil {
		return fmt.Errorf("replace the adapter: %w", err)
	}
	return nil
}

func (in Installer) plan(npm, node, staging, tmp string) installPlan {
	env := []string{
		"HOME=" + tmp, "TMPDIR=" + tmp, "TEMP=" + tmp, "TMP=" + tmp,
		"npm_config_cache=" + in.Dir.NPMCache(), "npm_config_userconfig=" + filepath.Join(tmp, ".npmrc"),
		"npm_config_registry=https://" + NPMRegistry + "/", "npm_config_update_notifier=false",
	}
	for _, kv := range in.Env {
		name, _, _ := strings.Cut(kv, "=")
		if allowed(name, runAllow, runtime.GOOS == "windows") && !slices.Contains(hostProxyEnv, name) &&
			name != "HOME" && !strings.HasPrefix(name, "npm_config_") {
			env = append(env, kv)
		}
	}

	hidden, reopened := sandbox.SystemHidden(runtime.GOOS)
	return installPlan{
		argv: []string{npm, "ci", "--prefix", staging, "--ignore-scripts", "--no-audit", "--no-fund"},
		env:  env,
		policy: sandbox.PolicyOpts{
			Folder:   staging,
			Home:     in.Dir.NPMCache(),
			Temp:     tmp,
			Installs: readRoots(installRoot(npm), nodePrefix(node)),
			System:   sandbox.SystemRoots(runtime.GOOS, ""),
			Hidden:   hidden,
			Reopened: reopened,
			Exe:      in.Exe,
		},
	}
}

func (in Installer) startProxy(ctx context.Context, tmp, secret string) (*netproxy.Proxy, sandbox.Endpoint, error) {
	proxy := netproxy.New(netproxy.Opts{
		Allow:      netproxy.Rule{Domains: []string{NPMRegistry}, Ports: []int{443}},
		Upstream:   func() *url.URL { return HostProxy(in.Env) },
		Log:        in.Log,
		AllowLevel: slog.LevelDebug,
		Secret:     secret,
	})

	port, socket, err := proxy.Serve(ctx, tmp, runtime.GOOS == "linux")
	return proxy, sandbox.Endpoint{Port: port, Socket: socket}, err
}

func proxyEnv(proxyURL string) []string {
	var env []string
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy",
		"npm_config_proxy", "npm_config_https_proxy"} {
		env = append(env, name+"="+proxyURL)
	}
	return append(env, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost", "NODE_USE_ENV_PROXY=1")
}

func hostProxies(env []string) []string {
	var out []string
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(hostProxyEnv, name) {
			out = append(out, kv)
		}
	}
	return out
}

func HostProxy(env []string) *url.URL {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if u, err := url.Parse(EnvValue(env, name)); err == nil && u.Scheme == "http" && u.Host != "" {
			return u
		}
	}
	return nil
}

func tail(out []byte) string {
	s := strings.TrimSpace(string(out))
	if len(s) > maxInstallOutput {
		s = s[len(s)-maxInstallOutput:]
	}
	return s
}
