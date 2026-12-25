package folders

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/desklet-io/desklet/internal/changes"
)

const (
	maxSlug          = 40
	tailLen          = 6
	defaultMaxCopies = 20
	defaultMargin    = 2 << 30
)

var (
	taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	nonSlug       = regexp.MustCompile(`[^a-z0-9]+`)
)

type Copy struct {
	Path     string
	Branch   string
	Base     *Base
	FromHead bool
}

type Base struct {
	Commit string
	Tree   string
	// the commit the task branch starts at
	Start string
	// Commit holds the folder's uncommitted files on top of Start and lives only in the task's base store
	Snapshot bool
	Branch   string
}

var ErrNoBranch = errors.New("no such branch")

type Worktrees struct {
	// a nil base with no error means the folder's uncommitted files cannot be copied
	Snapshot func(ctx context.Context, repo, store string) (*Base, error)
	Store    func(task string) (string, error)
	// the base a task's record holds, for a copy made again from its existing branch
	Recorded  func(task string) (Base, bool)
	MaxCopies int
	Margin    uint64
	FreeSpace func(path string) (uint64, error)

	mu    sync.Mutex
	repos map[string]*sync.Mutex
}

func (w *Worktrees) Worktree(ctx context.Context, repo, taskID, title, from string) (Copy, error) {
	return w.WorktreeAt(ctx, repo, taskID, title, from, "")
}

// WorktreeAt starts a new copy at commit instead of from's tip, recording from as the branch the work started on
func (w *Worktrees) WorktreeAt(ctx context.Context, repo, taskID, title, from, commit string) (Copy, error) {
	if !taskIDPattern.MatchString(taskID) {
		return Copy{}, fmt.Errorf("make worktree: bad task id %q", taskID)
	}

	repo = ResolveLoose(repo)
	unlock := w.lock(repo)
	defer unlock()

	if err := CheckDesklet(repo); err != nil {
		return Copy{}, err
	}

	dir := filepath.Join(repo, ".desklet", "worktrees")
	if err := mkdirReal(filepath.Dir(dir)); err != nil {
		return Copy{}, err
	}
	if err := mkdirReal(dir); err != nil {
		return Copy{}, err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err != nil || !samePath(filepath.Dir(filepath.Dir(resolved)), repo) {
		return Copy{}, fmt.Errorf("the folder %s leads outside the repository", dir)
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Lstat(ignore); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(ignore, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // a plain .gitignore
		if err != nil {
			return Copy{}, fmt.Errorf("write worktree ignore: %w", err)
		}
		_, werr := f.WriteString("*\n")
		if err := errors.Join(werr, f.Close()); err != nil {
			return Copy{}, fmt.Errorf("write worktree ignore: %w", err)
		}
	}

	list, err := liveWorktrees(ctx, repo, dir)
	if err != nil {
		return Copy{}, err
	}

	path := filepath.Join(dir, taskID)
	for _, wt := range list {
		if samePath(ResolveLoose(wt.Path), path) {
			return wt, nil
		}
	}

	branch := branchName(taskID, title)
	for _, wt := range list {
		if wt.Branch == branch {
			return Copy{}, fmt.Errorf("the branch %s is checked out in another copy", branch)
		}
	}
	_, err = repoGit(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	exists := err == nil

	var start *Base
	if !exists {
		if start, err = startBase(ctx, repo, from, commit); err != nil {
			return Copy{}, err
		}
	}

	measured := "HEAD"
	if start != nil {
		measured = start.Commit
	}
	if err := w.roomFor(ctx, repo, dir, list, measured); err != nil {
		return Copy{}, err
	}

	args := []string{"worktree", "add"}
	if exists {
		attrs, err := w.startAttributes(ctx, repo, taskID)
		if err != nil {
			return Copy{}, err
		}
		if _, err := runGitEnv(ctx, []string{"GIT_ATTR_SOURCE=" + attrs}, repoArgs(repo), append(args, path, branch)); err != nil {
			return Copy{}, err
		}
		if err := w.overlayRecorded(ctx, repo, taskID, path, branch); err != nil {
			return Copy{}, errors.Join(err, discardCopy(ctx, repo, path, ""))
		}
		return Copy{Path: path, Branch: branch}, nil
	}

	base, fromHead := Base{}, false
	if start != nil {
		base = *start
		base.Start = base.Commit
	} else if base, fromHead, err = w.base(ctx, repo, taskID); err != nil {
		return Copy{}, err
	}
	if _, err := repoGit(ctx, repo, append(args, "-b", branch, path, base.Start)...); err != nil {
		return Copy{}, err
	}
	if base.Snapshot {
		if err := w.overlay(ctx, repo, path, taskID, base, base.Start); err != nil {
			return Copy{}, errors.Join(err, discardCopy(ctx, repo, path, branch))
		}
	}
	return Copy{Path: path, Branch: branch, Base: &base, FromHead: fromHead}, nil
}

// the branch holds what an agent wrote, so its own .gitattributes must not pick one of the person's smudge drivers
func (w *Worktrees) startAttributes(ctx context.Context, repo, taskID string) (string, error) {
	if w.Recorded != nil {
		if b, ok := w.Recorded(taskID); ok && cmp.Or(b.Start, b.Commit) != "" {
			return cmp.Or(b.Start, b.Commit), nil
		}
	}
	return repoGit(ctx, repo, "hash-object", "-t", "tree", os.DevNull)
}

func (w *Worktrees) overlayRecorded(ctx context.Context, repo, taskID, path, branch string) error {
	if w.Recorded == nil {
		return nil
	}
	b, ok := w.Recorded(taskID)
	if !ok || !b.Snapshot || b.Start == "" {
		return nil
	}
	tip, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return err
	}
	return w.overlay(ctx, repo, path, taskID, b, tip)
}

func (w *Worktrees) overlay(ctx context.Context, repo, path, taskID string, b Base, tip string) error {
	if w.Store == nil {
		return errors.New("write the uncommitted files: no base store")
	}
	store, err := w.Store(taskID)
	if err != nil {
		return err
	}
	p, err := changes.OpenPrivate(ctx, path, store, b.Tree)
	if err != nil {
		return err
	}

	startTree, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", b.Start+"^{tree}")
	if err != nil {
		return err
	}
	if err := p.Keep(ctx, startTree, b.Tree); err != nil {
		return err
	}
	list, err := p.Diff(ctx, startTree, b.Tree)
	if err != nil {
		return err
	}

	if tip != b.Start {
		tipTree, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", tip+"^{tree}")
		if err != nil {
			return err
		}
		if err := p.Keep(ctx, startTree, tipTree); err != nil {
			return err
		}
		committed, err := p.Diff(ctx, startTree, tipTree)
		if err != nil {
			return err
		}
		if shared := sharedPath(list, committed); shared != "" {
			return fmt.Errorf("the task's commit and the folder's uncommitted edits both change %s; "+
				"Discard the task's changes and write to it again", shared)
		}
	}

	if err := p.Write(ctx, list); err != nil {
		return fmt.Errorf("write the uncommitted files: %w", err)
	}
	return nil
}

func sharedPath(a, b []changes.Change) string {
	in := make(map[string]bool, len(a))
	for _, c := range a {
		in[c.Path] = true
	}
	for _, c := range b {
		if in[c.Path] {
			return c.Path
		}
	}
	return ""
}

func discardCopy(ctx context.Context, repo, path, branch string) error {
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove worktree: %w", err)
	}
	if err := dropRecord(ctx, repo, path); err != nil {
		return err
	}
	if branch == "" {
		return nil
	}
	_, err := repoGit(ctx, repo, "branch", "-D", branch)
	return err
}

// startBase is the base of a new copy that does not start from the folder: nil when it does
func startBase(ctx context.Context, repo, from, commit string) (*Base, error) {
	switch {
	case commit != "":
		b, err := commitBase(ctx, repo, commit)
		b.Branch = from
		return &b, err
	case from != "":
		b, err := branchBase(ctx, repo, from)
		return &b, err
	}
	return nil, nil //nolint:nilnil // no start branch means the copy starts from the folder
}

func branchBase(ctx context.Context, repo, name string) (Base, error) {
	commit, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", "--end-of-options", "refs/heads/"+name+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return Base{}, fmt.Errorf("%w: %s", ErrNoBranch, name)
	}
	if err != nil {
		return Base{}, err
	}

	b, err := commitBase(ctx, repo, commit)
	b.Branch = name
	return b, err
}

func commitBase(ctx context.Context, repo, commit string) (Base, error) {
	commit, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", "--end-of-options", commit+"^{commit}")
	if err != nil {
		return Base{}, err
	}

	tree, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", commit+"^{tree}")
	if err != nil {
		return Base{}, err
	}
	return Base{Commit: commit, Tree: tree}, nil
}

func (w *Worktrees) roomFor(ctx context.Context, repo, dir string, list []Copy, rev string) error {
	limit := cmp.Or(w.MaxCopies, defaultMaxCopies)
	if n := countIn(list, dir); n >= limit {
		return fmt.Errorf("the folder already has %d copies of tasks; end some of them first with a delivery, "+
			"Apply without commit or Discard", n)
	}

	size, err := checkoutSize(ctx, repo, rev)
	if err != nil {
		return err
	}
	free, err := w.freeSpace(repo)
	if err != nil {
		return err
	}
	if need := size + cmp.Or(w.Margin, defaultMargin); free < need {
		return fmt.Errorf("a copy needs about %s of free space and the disk has %s; free some space and send the task again",
			gigabytes(need), gigabytes(free))
	}
	return nil
}

func (w *Worktrees) freeSpace(path string) (uint64, error) {
	if w.FreeSpace != nil {
		return w.FreeSpace(path)
	}
	return freeSpace(path)
}

func countIn(list []Copy, dir string) int {
	n := 0
	for _, wt := range list {
		if samePath(filepath.Dir(ResolveLoose(wt.Path)), dir) {
			n++
		}
	}
	return n
}

func checkoutSize(ctx context.Context, repo, rev string) (uint64, error) {
	out, err := repoGit(ctx, repo, "ls-tree", "-r", "-l", "-z", rev)
	if err != nil {
		return 0, err
	}

	var total uint64
	for entry := range strings.SplitSeq(out, "\x00") {
		meta, _, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if len(fields) != 4 || fields[1] != "blob" {
			continue
		}
		if n, err := strconv.ParseUint(fields[3], 10, 64); err == nil {
			total += n
		}
	}
	return total, nil
}

func gigabytes(n uint64) string {
	return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + " GB"
}

func mkdirReal(dir string) error {
	err := os.Mkdir(dir, 0o755) //nolint:gosec // a folder inside the person's own repository
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("make worktree dir: %w", err)
	}

	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("make worktree dir: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return nil
}

func (w *Worktrees) base(ctx context.Context, repo, taskID string) (Base, bool, error) {
	if w.Snapshot == nil {
		b, err := headBase(ctx, repo)
		b.Start = b.Commit
		return b, false, err
	}

	store := ""
	if w.Store != nil {
		var err error
		if store, err = w.Store(taskID); err != nil {
			return Base{}, false, err
		}
	}
	b, err := w.Snapshot(ctx, repo, store)
	if err != nil {
		return Base{}, false, err
	}
	head, err := headBase(ctx, repo)
	head.Start = head.Commit
	if err != nil || b == nil {
		return head, b == nil, err
	}
	if b.Start == "" {
		b.Start = head.Commit
	}
	b.Snapshot, b.Branch = b.Commit != b.Start, head.Branch
	return *b, false, nil
}

func Existing(ctx context.Context, repo, taskID string) (Copy, bool, error) {
	if !taskIDPattern.MatchString(taskID) {
		return Copy{}, false, fmt.Errorf("find worktree: bad task id %q", taskID)
	}

	repo = ResolveLoose(repo)
	path := filepath.Join(repo, ".desklet", "worktrees", taskID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return Copy{}, false, nil
	}

	list, err := worktrees(ctx, repo)
	if err != nil {
		return Copy{}, false, err
	}
	for _, wt := range list {
		if samePath(ResolveLoose(wt.Path), path) {
			return wt, true, nil
		}
	}
	return Copy{}, false, nil
}

func (w *Worktrees) Apply(ctx context.Context, o ApplyOpts) ApplyResult {
	unlock := w.lock(ResolveLoose(o.Repo))
	defer unlock()
	return Apply(ctx, o)
}

func (w *Worktrees) Remove(ctx context.Context, repo string, cp Copy, busy func() bool) (bool, error) {
	repo = ResolveLoose(repo)
	unlock := w.lock(repo)
	defer unlock()

	if busy() {
		return false, nil
	}
	if !samePath(filepath.Dir(ResolveLoose(cp.Path)), filepath.Join(repo, ".desklet", "worktrees")) ||
		!strings.HasPrefix(cp.Branch, "desklet/") {
		return false, fmt.Errorf("remove worktree: %s is not a copy made by Desklet", cp.Path)
	}

	list, err := worktrees(ctx, repo)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(list, func(wt Copy) bool { return samePath(ResolveLoose(wt.Path), ResolveLoose(cp.Path)) }) {
		// git follows a folder swapped for a link mid-removal; Go's RemoveAll never does
		if err := os.RemoveAll(cp.Path); err != nil {
			return false, fmt.Errorf("remove worktree: %w", err)
		}
		if err := dropRecord(ctx, repo, cp.Path); err != nil {
			return false, err
		}
	}
	if _, err := repoGit(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+cp.Branch); err != nil {
		return true, nil
	}
	if _, err := repoGit(ctx, repo, "branch", "-D", cp.Branch); err != nil {
		return false, err
	}
	return true, nil
}

func headBase(ctx context.Context, repo string) (Base, error) {
	out, err := repoGit(ctx, repo, "rev-parse", "HEAD^{commit}", "HEAD^{tree}")
	if err != nil {
		return Base{}, err
	}

	ids := strings.Fields(out)
	if len(ids) != 2 {
		return Base{}, fmt.Errorf("resolve HEAD: unexpected rev-parse output %q", out)
	}

	branch, _ := repoGit(ctx, repo, "symbolic-ref", "-q", "--short", "HEAD")
	return Base{Commit: ids[0], Tree: ids[1], Branch: branch}, nil
}

func repoGit(ctx context.Context, repo string, args ...string) (string, error) {
	return runGit(ctx, repoArgs(repo), args)
}

func repoArgs(repo string) []string {
	return []string{"-C", repo, "--git-dir=" + filepath.Join(repo, ".git")}
}

func (w *Worktrees) Lock(repo string) func() {
	return w.lock(ResolveLoose(repo))
}

func (w *Worktrees) lock(repo string) func() {
	key := pathKey(repo)

	w.mu.Lock()
	if w.repos == nil {
		w.repos = map[string]*sync.Mutex{}
	}
	m, ok := w.repos[key]
	if !ok {
		m = &sync.Mutex{}
		w.repos[key] = m
	}
	w.mu.Unlock()

	m.Lock()
	return m.Unlock
}

func branchName(taskID, title string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > maxSlug {
		slug = strings.TrimRight(slug[:maxSlug], "-")
	}
	if slug == "" {
		slug = "task"
	}

	tail := taskID
	if len(tail) > tailLen {
		tail = tail[len(tail)-tailLen:]
	}
	return "desklet/" + slug + "-" + tail
}

func liveWorktrees(ctx context.Context, repo, dir string) ([]Copy, error) {
	list, err := worktrees(ctx, repo)
	if err != nil {
		return nil, err
	}

	live := list[:0]
	for _, wt := range list {
		if _, err := os.Stat(wt.Path); errors.Is(err, os.ErrNotExist) && samePath(filepath.Dir(wt.Path), dir) {
			if err := dropRecord(ctx, repo, wt.Path); err != nil {
				return nil, err
			}
			continue
		}
		live = append(live, wt)
	}
	return live, nil
}

// a leftover process can rebuild a copy at its path, and git removing a path walks into what is there
func dropRecord(ctx context.Context, repo, copyPath string) error {
	common, err := repoGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("drop worktree record: %w", err)
	}

	dir := filepath.Join(strings.TrimSpace(common), "worktrees")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("drop worktree record: %w", err)
	}

	want := resolveParent(copyPath)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		gitdir, err := readGitdir(filepath.Join(dir, e.Name(), "gitdir"))
		if err == nil && !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(dir, e.Name(), gitdir)
		}
		if err != nil || !samePath(resolveParent(filepath.Dir(gitdir)), want) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("drop worktree record: %w", err)
		}
	}
	return nil
}

func readGitdir(p string) (string, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return "", fmt.Errorf("%s is not a gitdir file", p)
	}

	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return filepath.FromSlash(strings.TrimSpace(string(data))), nil
}

func resolveParent(p string) string {
	return filepath.Join(ResolveLoose(filepath.Dir(p)), filepath.Base(p))
}

func worktrees(ctx context.Context, repo string) ([]Copy, error) {
	out, err := repoGit(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	var list []Copy
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			list = append(list, Copy{Path: filepath.FromSlash(strings.TrimPrefix(line, "worktree "))})
		case strings.HasPrefix(line, "branch ") && len(list) > 0:
			list[len(list)-1].Branch = strings.TrimPrefix(line, "branch refs/heads/")
		}
	}
	return list, nil
}
