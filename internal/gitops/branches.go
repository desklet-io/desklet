package gitops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxBranches    = 200
	maxBranchBytes = 255
	defaultRemote  = "origin"
)

type List struct {
	Names   []string
	Head    string
	Default string
	Tips    map[string]string
}

type Remote struct {
	Name string
	URL  string
}

func (g *Git) Branches(ctx context.Context, repo string) (List, error) {
	out, err := g.run(ctx, repo, "for-each-ref", "--sort=-committerdate", "--format=%(objectname) %(refname)",
		headsPrefix)
	if err != nil {
		return List{}, err
	}

	list := List{Tips: map[string]string{}}
	tips := map[string]string{}
	for line := range strings.Lines(out) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		name := strings.TrimPrefix(ref, headsPrefix)
		tips[name] = sha
		// room for the head and the default, added after the loop
		if len(list.Names) < MaxBranches-2 && listable(name) {
			list.Names = append(list.Names, name)
		}
	}

	if list.Head, err = g.head(ctx, repo); err != nil {
		return List{}, err
	}
	list.add(list.Head)

	remote, err := g.Remote(ctx, repo, list.Head)
	if err != nil {
		return List{}, err
	}
	if remote.Name != "" {
		list.Default = g.remoteDefault(ctx, repo, remote.Name)
		list.add(list.Default)
	}

	for _, n := range list.Names {
		list.Tips[n] = tips[n]
	}
	return list, nil
}

func (g *Git) Version(ctx context.Context) (string, error) {
	out, err := g.run(ctx, "", "version")
	if err != nil {
		return "", err
	}

	fields := strings.Fields(out)
	if len(fields) < 3 {
		return "", fmt.Errorf("git version: unexpected output %q", out)
	}
	return fields[2], nil
}

func (l *List) add(name string) {
	if name != "" && !slices.Contains(l.Names, name) {
		l.Names = append(l.Names, name)
	}
}

func (g *Git) head(ctx context.Context, repo string) (string, error) {
	out, err := g.run(ctx, repo, "symbolic-ref", "-q", "HEAD")
	if exitCode(err) == 1 {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	name, ok := strings.CutPrefix(out, headsPrefix)
	if !ok || !listable(name) {
		return "", nil
	}
	if _, err := g.Resolve(ctx, repo, name); err != nil {
		return "", nil //nolint:nilerr // an unborn HEAD has no branch to list
	}
	return name, nil
}

func (g *Git) remoteDefault(ctx context.Context, repo, remote string) string {
	out, err := g.run(ctx, repo, "symbolic-ref", "-q", "refs/remotes/"+remote+"/HEAD")
	if err != nil {
		return ""
	}

	name, ok := strings.CutPrefix(out, "refs/remotes/"+remote+"/")
	if !ok || !listable(name) {
		return ""
	}
	if _, err := g.Resolve(ctx, repo, name); err != nil {
		return ""
	}
	return name
}

func (g *Git) Remote(ctx context.Context, repo, branch string) (Remote, error) {
	name := ""
	if branch != "" {
		out, err := g.run(ctx, repo, "config", "--get", "branch."+branch+".remote")
		if err != nil && exitCode(err) != 1 {
			return Remote{}, err
		}
		name = out
	}
	if name == "" || name == "." {
		name = defaultRemote
	}

	out, err := g.run(ctx, repo, "remote", "get-url", "--end-of-options", name)
	if exitCode(err) == 2 {
		return Remote{}, nil
	}
	if err != nil {
		return Remote{}, err
	}
	return Remote{Name: name, URL: out}, nil
}

func (g *Git) CheckedOut(ctx context.Context, repo, branch string) (string, error) {
	path, _, err := g.checkedOut(ctx, repo, branch)
	return path, err
}

// the main folder is the first worktree git lists
func (g *Git) checkedOut(ctx context.Context, repo, branch string) (path string, main bool, err error) {
	out, err := g.run(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", false, err
	}

	n := 0
	for field := range strings.SplitSeq(out, "\x00") {
		if p, ok := strings.CutPrefix(field, "worktree "); ok {
			path = filepath.FromSlash(p)
			n++
		}
		head, ok := strings.CutPrefix(field, "branch "+headsPrefix)
		if !ok || !strings.EqualFold(head, branch) {
			continue
		}
		if head != branch {
			folds, err := g.foldsCase(ctx, repo)
			if err != nil {
				return "", false, err
			}
			if !folds {
				continue
			}
		}
		return path, n == 1, nil
	}
	return "", false, nil
}

// on macOS and Windows a HEAD naming Master is on the ref file of master
func (g *Git) foldsCase(ctx context.Context, repo string) (bool, error) {
	common, err := g.run(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false, err
	}
	upper, err := os.Stat(filepath.Join(common, "HEAD"))
	if err != nil {
		return false, fmt.Errorf("read the repository: %w", err)
	}
	lower, err := os.Stat(filepath.Join(common, "head"))
	return err == nil && os.SameFile(upper, lower), nil
}

// the server refuses the whole state report for one name outside these rules
func listable(name string) bool {
	return name != "" && name != "@" && len(name) <= maxBranchBytes && utf8.ValidString(name) &&
		!deskletBranch(name) && !strings.HasPrefix(name, "-") &&
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError })
}
