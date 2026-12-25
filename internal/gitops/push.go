package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var (
	ErrNoRemote     = errors.New("the branch has no remote")
	ErrRejected     = errors.New("the remote has newer commits")
	ErrRemoteExists = errors.New("the remote already has a branch with that name")
	ErrSignIn       = errors.New("the remote did not accept the sign-in")
	ErrUnreachable  = errors.New("the remote cannot be reached")
	ErrNoLFS        = errors.New("the folder uses Git LFS and git-lfs is not installed")
	ErrLFSConfig    = errors.New("the folder's .lfsconfig differs from the commit")
)

var (
	signInHints = []string{"permission denied", "authentication failed", "could not read username",
		"could not read password", "invalid username or password", "host key verification failed",
		"the requested url returned error: 403"}
	unreachableHints = []string{"could not resolve", "connection refused", "timed out", "network is unreachable",
		"unable to access", "could not read from remote", "does not appear to be a git repository",
		"repository not found"}
)

type Destination struct {
	Remote string
	Branch string
	// without an upstream the push may only create a new remote branch
	Upstream bool
}

type PushSpec struct {
	Repo   string
	Branch string
	Sha    string
}

type PushResult struct {
	Destination
	Already bool
}

func (g *Git) PushDestination(ctx context.Context, repo, branch string) (Destination, error) {
	remote, err := g.Remote(ctx, repo, branch)
	if err != nil {
		return Destination{}, err
	}
	if remote.Name == "" || strings.HasPrefix(remote.Name, "-") {
		return Destination{}, fmt.Errorf("%w: %s", ErrNoRemote, branch)
	}

	tracked, err := g.config(ctx, repo, "branch."+branch+".remote")
	if err != nil {
		return Destination{}, err
	}
	merge, err := g.config(ctx, repo, "branch."+branch+".merge")
	if err != nil {
		return Destination{}, err
	}
	if dst, ok := strings.CutPrefix(merge, headsPrefix); ok && tracked == remote.Name && dst != "" {
		return Destination{Remote: remote.Name, Branch: dst, Upstream: true}, nil
	}
	return Destination{Remote: remote.Name, Branch: branch}, nil
}

func (g *Git) Push(ctx context.Context, s PushSpec) (PushResult, error) {
	if deskletBranch(s.Branch) {
		return PushResult{}, fmt.Errorf("%w: %q", ErrBadBranch, s.Branch)
	}
	if !CommitID(s.Sha) {
		return PushResult{}, fmt.Errorf("%w: %q", ErrBadCommit, s.Sha)
	}

	dst, err := g.PushDestination(ctx, s.Repo, s.Branch)
	if err != nil {
		return PushResult{}, err
	}
	res := PushResult{Destination: dst}
	env := pushEnv(ctx)

	tip, err := g.remoteTip(ctx, s.Repo, env, dst)
	if err != nil {
		return res, err
	}
	if tip == s.Sha {
		res.Already = true
		return res, g.setUpstream(ctx, s.Repo, s.Branch, dst)
	}
	if !dst.Upstream && tip != "" {
		return res, fmt.Errorf("%w: %s", ErrRemoteExists, dst.Branch)
	}

	if err := g.pushLFS(ctx, s.Repo, env, dst.Remote, s.Sha); err != nil {
		return res, err
	}

	args := []string{"push", "--porcelain", "--no-verify"}
	if !dst.Upstream {
		args = append(args, "--force-with-lease="+headsPrefix+dst.Branch+":")
	}
	args = append(args, "--", dst.Remote, s.Sha+":"+headsPrefix+dst.Branch)
	if out, err := g.exec(ctx, s.Repo, call{env: env, timeout: transferTimeout}, args...); err != nil {
		return res, pushError(err, out, dst)
	}
	return res, g.setUpstream(ctx, s.Repo, s.Branch, dst)
}

// FetchBranch brings the remote branch's tip into the repository and answers it; no ref of the person's moves
func (g *Git) FetchBranch(ctx context.Context, repo string, dst Destination) (string, error) {
	if dst.Remote == "" || strings.HasPrefix(dst.Remote, "-") {
		return "", fmt.Errorf("%w: %s", ErrNoRemote, dst.Branch)
	}

	unlock := g.lock(repo)
	defer unlock()

	args := []string{"fetch", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--refmap=", "--",
		dst.Remote, headsPrefix + dst.Branch}
	if out, err := g.exec(ctx, repo, call{env: pushEnv(ctx), timeout: transferTimeout}, args...); err != nil {
		return "", pushError(err, out, dst)
	}

	tip, err := g.remoteTip(ctx, repo, pushEnv(ctx), dst)
	if err != nil {
		return "", err
	}
	if !CommitID(tip) {
		return "", fmt.Errorf("%w: %s", ErrNoBranch, dst.Branch)
	}
	if _, err := g.run(ctx, repo, "cat-file", "-e", "--end-of-options", tip+"^{commit}"); err != nil {
		return "", fmt.Errorf("fetch %s: the tip did not arrive: %w", dst.Branch, err)
	}
	return tip, nil
}

func (g *Git) remoteTip(ctx context.Context, repo string, env []string, dst Destination) (string, error) {
	ref := headsPrefix + dst.Branch
	out, err := g.exec(ctx, repo, call{env: env}, "ls-remote", "--heads", "--", dst.Remote, ref)
	if err != nil {
		return "", pushError(err, "", dst)
	}

	for line := range strings.Lines(out) {
		sha, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && name == ref {
			return sha, nil
		}
	}
	return "", nil
}

func (g *Git) setUpstream(ctx context.Context, repo, branch string, dst Destination) error {
	if dst.Upstream {
		return nil
	}

	unlock := g.lock(repo)
	defer unlock()

	if _, err := g.run(ctx, repo, "config", "branch."+branch+".remote", dst.Remote); err != nil {
		return err
	}
	_, err := g.run(ctx, repo, "config", "branch."+branch+".merge", headsPrefix+dst.Branch)
	return err
}

// hooks are off, so LFS's own pre-push never uploads the large files
func (g *Git) pushLFS(ctx context.Context, repo string, env []string, remote, sha string) error {
	uses, err := g.usesLFS(ctx, repo, sha)
	if err != nil || !uses {
		return err
	}
	if err := g.checkLFSConfig(ctx, repo, sha); err != nil {
		return err
	}

	// git finds git-lfs on its own paths (Git for Windows keeps it off PATH); without it, git runs an `lfs` alias
	env = append(slices.Clip(env), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=alias.lfs", "GIT_CONFIG_VALUE_0=")
	_, err = g.exec(ctx, repo, call{env: env}, "lfs", "version")
	if exitCode(err) > 0 {
		return ErrNoLFS
	}
	if err != nil {
		return err
	}

	if out, err := g.exec(ctx, repo, call{env: env, timeout: transferTimeout}, "lfs", "push", remote, sha); err != nil {
		return pushError(err, out, Destination{Remote: remote})
	}
	return nil
}

// git-lfs takes the server from the folder's .lfsconfig, which a run in the folder can write
func (g *Git) checkLFSConfig(ctx context.Context, repo, sha string) error {
	top, err := g.run(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}

	committed, err := g.run(ctx, repo, "cat-file", "blob", sha+":.lfsconfig")
	if exitCode(err) > 0 {
		committed, err = "", nil
	}
	if err != nil {
		return err
	}

	inFolder, err := os.ReadFile(filepath.Join(top, ".lfsconfig"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrLFSConfig
	}

	if lfsConfigText(string(inFolder)) != lfsConfigText(committed) {
		return ErrLFSConfig
	}
	return nil
}

func lfsConfigText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r", ""))
}

func (g *Git) usesLFS(ctx context.Context, repo, sha string) (bool, error) {
	_, err := g.run(ctx, repo, "grep", "-q", "-F", "-e", "filter=lfs", sha, "--", "*.gitattributes")
	if err == nil {
		return true, nil
	}
	if exitCode(err) != 1 {
		return false, err
	}

	path, err := g.run(ctx, repo, "rev-parse", "--git-path", "info/attributes")
	if err != nil {
		return false, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, path)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return strings.Contains(string(data), "filter=lfs"), nil
}

// the remote's own words never leave this function: they may hold a URL with a token or a server banner
func pushError(err error, porcelain string, dst Destination) error {
	switch {
	case strings.Contains(porcelain, "(stale info)"):
		return fmt.Errorf("%w: %s", ErrRemoteExists, dst.Branch)
	case strings.Contains(porcelain, "[rejected]"):
		return fmt.Errorf("%w: %s", ErrRejected, dst.Branch)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %s", ErrUnreachable, dst.Remote)
	}

	var e *exitError
	if !errors.As(err, &e) {
		return err
	}
	stderr := strings.ToLower(e.stderr)
	for _, hint := range signInHints {
		if strings.Contains(stderr, hint) {
			return fmt.Errorf("%w: %s", ErrSignIn, dst.Remote)
		}
	}
	for _, hint := range unreachableHints {
		if strings.Contains(stderr, hint) {
			return fmt.Errorf("%w: %s", ErrUnreachable, dst.Remote)
		}
	}
	return fmt.Errorf("git %s to %s failed with exit code %d", e.cmd, dst.Remote, e.code)
}

func pushEnv(ctx context.Context) []string {
	if os.Getenv("SSH_AUTH_SOCK") != "" {
		return nil
	}
	if sock, _ := serviceSSHAuthSock(ctx); sock != "" {
		return []string{"SSH_AUTH_SOCK=" + sock}
	}
	return nil
}
