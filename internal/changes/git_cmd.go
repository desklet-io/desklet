package changes

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type gitCmd struct {
	dir, gitDir, hooks string
	objects, repo      string
	alts               []string
	index              string
	attrs              string
	env                []string
	onRead             func(id, typ string)
}

func (g *gitCmd) command(ctx context.Context, args ...string) *exec.Cmd {
	global := slices.Concat(Forced(g.hooks), ExplicitBare(),
		[]string{"-c", "core.untrackedCache=false", "-c", "color.ui=false", "-c", "core.quotePath=false"})
	if g.gitDir != "" {
		global = append(global, "--git-dir", g.gitDir, "--work-tree", g.dir)
	}

	cmd := exec.CommandContext(ctx, "git", append(global, args...)...)
	cmd.Dir = g.dir
	cmd.Env = append(Environ(), "GIT_INDEX_FILE="+g.index)
	if g.attrs != "" {
		cmd.Env = append(cmd.Env, "GIT_ATTR_SOURCE="+g.attrs)
	}
	cmd.Env = append(cmd.Env, g.env...)
	if g.objects != "" {
		cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+g.objects)
	}
	if alts := alternates(g.repo, g.alts); g.objects != "" && alts != "" {
		cmd.Env = append(cmd.Env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+alts)
	}
	cmd.WaitDelay = time.Second
	return cmd
}

// with an index, git may read an up-to-date worktree file in place of a blob
func (g *gitCmd) trees() *gitCmd {
	c := *g
	c.index += ".none"
	return &c
}

func (g *gitCmd) verified(store string) *gitCmd {
	c := g.trees()
	c.objects, c.repo, c.alts = store, "", nil
	return c
}

func (g *gitCmd) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := g.command(ctx, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), gitError(args[0], err, stderr.String())
	}
	return stdout.Bytes(), nil
}

func (g *gitCmd) head(ctx context.Context) (string, error) {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *gitCmd) revParse(ctx context.Context, rev string) (string, error) {
	out, err := g.run(ctx, nil, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *gitCmd) identity(ctx context.Context) []string {
	name, email := defaultName, defaultEmail
	if out, err := g.run(ctx, nil, "config", "user.name"); err == nil && strings.TrimSpace(string(out)) != "" {
		name = strings.TrimSpace(string(out))
	}
	if out, err := g.run(ctx, nil, "config", "user.email"); err == nil && strings.TrimSpace(string(out)) != "" {
		email = strings.TrimSpace(string(out))
	}
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}
}

func (g *gitCmd) emptyTree(ctx context.Context) (string, error) {
	out, err := g.run(ctx, []byte{}, "mktree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *gitCmd) untracked(ctx context.Context, maxFiles int, maxBytes int64) (nested, links []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := g.command(ctx, "ls-files", "-o", "--exclude-standard", "-z")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("list untracked: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("list untracked: %w", err)
	}

	nested, links, err = scanUntracked(out, g.dir, maxFiles, maxBytes)
	if err != nil {
		cancel()
		_ = cmd.Wait()
		return nil, nil, err
	}
	if err := cmd.Wait(); err != nil {
		return nil, nil, gitError("ls-files", err, stderr.String())
	}
	return nested, links, nil
}

func scanUntracked(out io.Reader, dir string, maxFiles int, maxBytes int64) (nested, links []string, err error) {
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	sc.Split(splitNUL)

	var count int
	var size int64
	for sc.Scan() {
		p := sc.Text()
		if strings.HasSuffix(p, "/") {
			nested = append(nested, strings.TrimSuffix(p, "/"))
			continue
		}

		if IsDependencyLink(dir, p) {
			links = append(links, p)
			continue
		}

		count++
		if fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			size += fi.Size()
		}
		if count > maxFiles || size > maxBytes {
			return nil, nil, ErrTooLarge
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("list untracked: %w", err)
	}
	return nested, links, nil
}

func (g *gitCmd) snapshot(ctx context.Context, nested, links []string) (string, error) {
	spec := []byte(".\x00")
	for _, n := range slices.Concat(nested, links) {
		spec = append(spec, ":(exclude,literal)"+n+"\x00"...)
	}
	if _, err := g.run(ctx, spec, "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", err
	}

	out, err := g.run(ctx, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *gitCmd) files(ctx context.Context, from, to string) ([]File, error) {
	out, err := g.trees().run(ctx, nil, "diff-tree", "-r", "-z", "-M", "--name-status", from, to)
	if err != nil {
		return nil, err
	}
	names, err := parseNameStatus(out)
	if err != nil {
		return nil, err
	}

	out, err = g.trees().run(ctx, nil, "diff-tree", "-r", "-z", "-M", "--numstat", from, to)
	if err != nil {
		return nil, err
	}
	stats, err := parseNumStat(out)
	if err != nil {
		return nil, err
	}
	return joinFiles(names, stats)
}

func (g *gitCmd) names(ctx context.Context, from, to string) ([]string, error) {
	out, err := g.trees().run(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--name-only", from, to)
	if err != nil {
		return nil, err
	}
	return splitZ(out), nil
}

func gitError(cmd string, err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	if r := []rune(stderr); len(r) > maxStderr {
		stderr = string(r[:maxStderr])
	}
	return fmt.Errorf("git %s: %w: %s", cmd, err, stderr)
}

// the person's config could run hooks or switch change detection off, so these are forced on every call
func Forced(hooks string) []string {
	return []string{"--no-pager", "-c", "core.hooksPath=" + hooks, "-c", "core.fsmonitor=false",
		"-c", "core.trustctime=true", "-c", "core.checkStat=default", "-c", "core.ignoreStat=false"}
}

// not for transfers: git hands it on to the receive-pack of a remote that is a local bare repository
func ExplicitBare() []string {
	return []string{"-c", "safe.bareRepository=explicit"}
}

var keptGitEnv = []string{"GIT_CONFIG_GLOBAL=", "GIT_CONFIG_NOSYSTEM=", "GIT_CONFIG_SYSTEM=", "GIT_EXEC_PATH="}

func Environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") && !slices.ContainsFunc(keptGitEnv, func(k string) bool {
			return strings.HasPrefix(kv, k)
		}) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1")
}

func StoreEnv(objects string, alts ...string) []string {
	return []string{"GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + alternates("", alts)}
}

func alternates(repo string, extra []string) string {
	var list []string
	for _, p := range append([]string{repo}, extra...) {
		if p != "" {
			list = append(list, quoteAlternate(p))
		}
	}
	return strings.Join(list, string(filepath.ListSeparator))
}

func quoteAlternate(path string) string {
	if !strings.ContainsAny(path, string(filepath.ListSeparator)+`"\`) {
		return path
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(path) + `"`
}

func splitNUL(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
