package host

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	textSandbox      = "Could not start the agent in its sandbox: %s."
	textBlocked      = "Blocked a connection to %s: not allowed by this computer's network rule."
	textRedirect     = "The agent created git files that can redirect git: %s. Desklet removed them."
	textRedirectKept = "The agent created git files that can redirect git: %s. " +
		"Desklet could not remove them: remove them before you use git in this folder."
	textRefs               = "The agent changed git refs other than its own: %s."
	textUnprotectedMessage = "The message from %s did not reach the agent: " +
		"this run started without protection, so only the owner's messages reach it."
	textUnprotectedAnswer = "The answer from %s did not reach the agent: " +
		"this run started without protection, so only the owner's answers reach it."
)

type sandboxRun struct {
	network  string
	read     []string
	proxy    *netproxy.Proxy
	redirect *sandbox.RedirectCheck
	gitDir   string
	since    uint64
	refs     sandbox.Refs
	live     map[string]bool
	hidden   hiddenTools
}

func (r *runner) protectedCommand(ctx context.Context, cwd, tmp string) (*exec.Cmd, string, error) {
	spec := r.rt.Spec
	linux := runtime.GOOS == "linux"
	sbx := &sandboxRun{}
	if r.sbx != nil {
		sbx.redirect = r.sbx.redirect
	}
	r.sbx = sbx

	home, err := r.pickHome(tmp)
	if err != nil {
		return nil, "", err
	}

	settings, err := r.settings()
	if err != nil {
		return nil, "", err
	}
	r.sbx.network, r.sbx.read = settings.NetworkRule(), r.readList(settings.Read)
	proxyEP, proxySecret, err := r.startProxy(ctx, tmp, r.sbx.network, linux)
	if err != nil {
		return nil, "", err
	}

	model := &gateway.Model{Vendor: *spec.Vendor, Key: spec.ModelKey(r.opts.Dir), Home: home}
	keyKind, modelPath := r.rt.Key, spec.ModelPath
	if r.way == runtimes.PaymentChatGPT {
		model.Vendor, model.Key = spec.ChatGPT.Vendor(), r.rt.ChatGPT.ModelKey
		keyKind, modelPath = gateway.KeyChatGPT, spec.ChatGPT.Path
	}
	var gatewayEP sandbox.Endpoint
	var urls gateway.URLs
	if linux {
		gatewayEP.Socket = filepath.Join(tmp, "gateway.sock")
		urls, err = r.opts.Gateway.AddUnix(r.start.Run, gatewayEP.Socket, model)
	} else {
		urls, err = r.opts.Gateway.Add(r.start.Run, model)
	}
	if err != nil {
		return nil, "", fmt.Errorf("add the run to the gateway: %w", err)
	}
	gatewayEP.Port = urls.Port
	modelURL := urls.Model + modelPath
	if err := spec.PrepareHome(home, modelURL, r.sbx.network, r.rt.Prefs); err != nil {
		return nil, "", err
	}

	if err := prepareObjectStore(r.folder.Path); err != nil {
		return nil, "", err
	}
	configs, err := changes.IncludedConfigs(ctx, r.folder.Path)
	if err != nil {
		return nil, "", fmt.Errorf("list the folder's git config files: %w", err)
	}
	hidden, reopened := sandbox.SystemHidden(runtime.GOOS)
	policy, err := sandbox.NewPolicy(sandbox.PolicyOpts{
		Folder: r.folder.Path, Worktree: r.rec.Worktree, Branch: r.rec.Branch, Home: home, Owned: spec.OwnedFiles(),
		Temp: tmp, Installs: r.rt.ReadPaths(), ReadList: append(slices.Clone(r.sbx.read), r.linkTargets()...),
		System: sandbox.SystemRoots(runtime.GOOS, DeveloperDir()), Hidden: hidden, Reopened: reopened,
		Configs: configs, Proxy: proxyEP, Gateway: gatewayEP, Exe: r.opts.Exe, Control: r.opts.Leader,
	})
	if err != nil {
		return nil, "", err
	}
	if err := r.snapshotGit(ctx, policy); err != nil {
		return nil, "", err
	}

	cmd, err := r.rt.ProtectedCommand(runtimes.Protected{
		Home: home, Temp: tmp, ProxyURL: netproxy.URL(proxyEP.Port, proxySecret), ModelURL: modelURL, Key: keyKind,
	})
	if err != nil {
		return nil, "", err
	}
	cmd.Env = append(cmd.Env, agentGitEnv...)
	cmd.Env = append(cmd.Env, gitIdentity(ctx, r.folder.Path)...)
	cmd.Dir = cwd
	r.sbx.hidden = r.hiddenTools(runtimes.EnvValue(cmd.Env, "PATH"), policy.Read)
	if err := r.opts.Wrap(cmd, policy); err != nil {
		return nil, "", err
	}
	return cmd, urls.MCP, nil
}

// existing packs and objects/info are read-only to the agent, so git must not repack or write store caches
var agentGitEnv = []string{"GIT_CONFIG_COUNT=5",
	"GIT_CONFIG_KEY_0=gc.auto", "GIT_CONFIG_VALUE_0=0",
	"GIT_CONFIG_KEY_1=maintenance.auto", "GIT_CONFIG_VALUE_1=false",
	"GIT_CONFIG_KEY_2=fetch.writeCommitGraph", "GIT_CONFIG_VALUE_2=false",
	"GIT_CONFIG_KEY_3=gc.writeCommitGraph", "GIT_CONFIG_VALUE_3=false",
	"GIT_CONFIG_KEY_4=pack.writeReverseIndex", "GIT_CONFIG_VALUE_4=false",
}

func prepareObjectStore(folder string) error {
	gitDir := filepath.Join(folder, ".git")
	if info, err := os.Lstat(gitDir); err != nil || !info.IsDir() {
		return nil
	}

	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return fmt.Errorf("open the git folder: %w", err)
	}
	defer root.Close()

	for _, dir := range []string{"objects/info", "objects/pack"} {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create .git/%s: %w", dir, err)
		}
	}
	return nil
}

func (r *runner) pickHome(tmp string) (string, error) {
	if r.start.Task.ID == "" {
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			return "", fmt.Errorf("create the program home: %w", err)
		}
		return home, nil
	}

	key, err := r.homeKey()
	if err != nil {
		return "", err
	}
	home, err := r.opts.Dir.TaskHome(key, r.start.Run, proc.BootID())
	if err != nil {
		return "", err
	}

	r.mu.Lock()
	r.home, r.taskHome = home, key
	r.mu.Unlock()
	return home, nil
}

func (r *runner) startProxy(ctx context.Context, tmp, network string, linux bool) (sandbox.Endpoint, string, error) {
	rule, err := netproxy.RuleFor(network, r.rt.Spec.ExtraDomains)
	if err != nil {
		return sandbox.Endpoint{}, "", err
	}

	secret := rand.Text()
	r.sbx.proxy = netproxy.New(netproxy.Opts{
		Allow:      rule,
		Upstream:   func() *url.URL { return runtimes.HostProxy(r.opts.Env) },
		OnDenied:   r.denied,
		Log:        r.log,
		AllowLevel: slog.LevelDebug,
		Secret:     secret,
	})

	port, socket, err := r.sbx.proxy.Serve(ctx, tmp, linux)
	return sandbox.Endpoint{Port: port, Socket: socket}, secret, err
}

func (r *runner) denied(host string) {
	r.mu.Lock()
	if !slices.Contains(r.blocked, host) {
		r.blocked = append(r.blocked, host)
	}
	r.mu.Unlock()

	r.events.error(fmt.Sprintf(textBlocked, host))
}

func (r *runner) blockedHosts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.blocked)
}

// the program home has no .gitconfig, so commits would lose the person's name and email
func gitIdentity(ctx context.Context, folder string) []string {
	var env []string
	for _, e := range []struct{ key, author, committer string }{
		{"user.name", "GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"},
		{"user.email", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"},
	} {
		out, err := sandbox.GitCommand(ctx, "-C", folder, "config", "--get", e.key).Output()
		if v := strings.TrimSpace(string(out)); err == nil && v != "" {
			env = append(env, e.author+"="+v, e.committer+"="+v)
		}
	}
	return env
}

func (r *runner) linkTargets() []string {
	var out []string
	for _, p := range r.linked {
		if target, ok := changes.DependencyTarget(r.rec.Worktree, p); ok {
			out = append(out, target)
		}
	}
	return out
}

func (r *runner) readRules() sandbox.ReadListRules {
	home, _ := os.UserHomeDir()
	cliDir, _ := credentials.DefaultDir()
	return sandbox.DefaultReadListRules(runtime.GOOS, home, r.opts.Dir.Root(), cliDir)
}

func (r *runner) hiddenTools(pathEnv string, roots []string) hiddenTools {
	home, _ := os.UserHomeDir()
	return hiddenTools{
		Home: home, HostDir: r.opts.Dir.CustomRoot(), Folders: sandbox.Hidden(pathEnv, roots, r.readRules()),
	}
}

func (r *runner) readList(paths []string) []string {
	rules := r.readRules()

	var out []string
	for _, p := range paths {
		resolved, err := rules.Check(p)
		if err != nil {
			r.log.Warn("skipped a path of the read list", "path", p, "err", err)
			continue
		}
		out = append(out, resolved)
	}
	return out
}

func (r *runner) snapshotGit(ctx context.Context, p sandbox.Policy) error {
	redirect, err := sandbox.NewRedirectCheck(p)
	if err != nil {
		return err
	}
	r.sbx.redirect = redirect
	watch := redirect.Watch()
	r.rec.Protected = &watch
	if _, err := os.Stat(p.GitDir); err != nil {
		return nil
	}

	since := r.opts.Refs.now()
	refs, err := sandbox.SnapshotRefs(ctx, p.GitDir)
	if err != nil {
		return err
	}

	live := map[string]bool{}
	if p.Worktree != "" {
		if live, err = sandbox.CheckedOut(ctx, p.GitDir); err != nil {
			return err
		}
		live["refs/heads/"+r.rec.Branch] = true
		live[sandbox.HeadRef] = true
	} else if branch := sandbox.HeadBranch(refs); branch != "" {
		live[branch] = true
	}
	r.sbx.gitDir, r.sbx.since, r.sbx.refs, r.sbx.live = p.GitDir, since, refs, live
	return nil
}

func (r *runner) checkGit(ctx context.Context) {
	if r.sbx == nil {
		r.keepBranch(ctx)
		return
	}

	if r.sbx.redirect != nil {
		removed, kept, err := r.sbx.redirect.Check()
		if err != nil {
			r.log.Warn("could not remove the git redirect files", "err", err)
		}
		if len(removed) > 0 {
			r.events.error(fmt.Sprintf(textRedirect, strings.Join(removed, ", ")))
		}
		if len(kept) > 0 {
			r.events.error(fmt.Sprintf(textRedirectKept, strings.Join(kept, ", ")))
		}
		r.noteGitChanges(append(removed, kept...))
	}
	// after the redirect check: a reflog link the run planted would take the branch move's log line elsewhere
	r.keepBranch(ctx)

	if r.sbx.refs != nil {
		since := r.opts.Refs.now()
		after, err := sandbox.SnapshotRefs(ctx, r.sbx.gitDir)
		if err != nil {
			r.log.Warn("could not read the git refs", "err", err)
			return
		}
		if r.rec.Worktree != "" {
			live, err := sandbox.CheckedOut(ctx, r.sbx.gitDir)
			if err != nil {
				r.log.Warn("could not read the copies", "err", err)
				return
			}
			maps.Copy(r.sbx.live, live)
		}
		changed := r.opts.Refs.foreign(r.sbx.gitDir, r.sbx.since, sandbox.ChangedRefs(r.sbx.refs, after, r.sbx.live), after)
		if len(changed) > 0 {
			r.events.error(fmt.Sprintf(textRefs, strings.Join(changed, ", ")))
			r.noteGitChanges(changed)
		}
		r.sbx.since, r.sbx.refs = since, after
	}
}

func (r *runner) noteGitChanges(what []string) {
	for _, w := range what {
		if !slices.Contains(r.gitChanges, w) {
			r.gitChanges = append(r.gitChanges, w)
		}
	}
}

func (r *runner) closeSandbox() {
	if r.sbx != nil && r.sbx.proxy != nil {
		r.sbx.proxy.Close()
	}
}

var DeveloperDir = sync.OnceValue(func() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.Command("/usr/bin/xcode-select", "-p").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
})
