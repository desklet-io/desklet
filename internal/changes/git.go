package changes

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	gitTimeout        = 5 * time.Minute
	maxStderr         = 300
	maxUntrackedFiles = 20000
	maxUntrackedBytes = 512 << 20
	snapshotMessage   = "Desklet: the folder as it was, with uncommitted files"
	defaultName       = "Desklet"
	defaultEmail      = "desklet@localhost"
	startSlack        = 2 * time.Second
	verifiedDir       = "verified"
)

var (
	ErrTooLarge = errors.New("too many untracked files to compare")
	ErrSparse   = errors.New("a sparse checkout cannot be compared")
	ErrNotTop   = errors.New("the folder is inside a repository, not at its top")
)

var infoFiles = []string{"info/exclude", "info/attributes"}

type Commit struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

type Opts struct {
	Dir       string
	GitDir    string
	Private   string
	Index     string
	TaskBase  *Commit
	Branch    string
	Start     string
	BaseStore string
	// the tree-ish whose .gitattributes git reads; the task base's tree, or HEAD's, when empty
	Attributes string

	Sensitive func(path string) bool
	Ignore    []string

	MaxUntrackedFiles int
	MaxUntrackedBytes int64
	MaxRecheckBytes   int64
	MaxEntries        int
	MaxHashBytes      int64
}

type Base struct {
	Dir      string `json:"dir"`
	GitDir   string `json:"gitDir"`
	Objects  string `json:"objects"`
	Private  string `json:"private"`
	Tree     string `json:"tree"`
	Commit   string `json:"commit,omitempty"`
	Head     string `json:"head,omitempty"`
	HeadTree string `json:"headTree,omitempty"`
	Revision string `json:"revision,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Start    string `json:"start,omitempty"`
	// BaseStore holds the objects of a task base that never enter the repository
	BaseStore string `json:"baseStore,omitempty"`
	// git reads .gitattributes only from this tree, so no filter or driver an agent named ever runs
	Attributes string            `json:"attributes,omitempty"`
	Nested     []string          `json:"nested,omitempty"`
	Info       map[string]string `json:"info"`
	Ignored    []Entry           `json:"ignored,omitempty"`
	InPlace    bool              `json:"inPlace,omitempty"`
	Started    int64             `json:"started,omitempty"`

	Sensitive func(path string) bool `json:"-"`

	MaxUntrackedFiles int   `json:"maxUntrackedFiles,omitempty"`
	MaxUntrackedBytes int64 `json:"maxUntrackedBytes,omitempty"`
	MaxRecheckBytes   int64 `json:"maxRecheckBytes,omitempty"`

	onRead func(id, typ string)
}

type Set struct {
	State    string
	Tree     string
	Head     string
	Files    []File
	Skipped  int
	Nested   []string
	Info     []string
	Diverged []string
	Tampered []Tampered

	IgnoredShown      []string
	Staged            []string
	Uncompared        map[string]int
	UncomparedTooMany bool

	base  *Base
	store string
	from  string
	order []File
	extra []File
	modes map[string]modePair
	diffs map[string]lineDiff
}

func StartGit(ctx context.Context, opts Opts) (*Base, error) {
	if err := os.MkdirAll(filepath.Join(opts.Private, "objects"), 0o700); err != nil {
		return nil, fmt.Errorf("make private objects: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(opts.Private, "hooks"), 0o700); err != nil {
		return nil, fmt.Errorf("make hooks dir: %w", err)
	}

	b := &Base{Dir: opts.Dir, GitDir: opts.GitDir, Private: opts.Private, Branch: opts.Branch, Sensitive: opts.Sensitive,
		Start: opts.Start, BaseStore: opts.BaseStore, InPlace: opts.TaskBase == nil, Started: time.Now().Add(-startSlack).UnixNano(),
		MaxUntrackedFiles: opts.MaxUntrackedFiles, MaxUntrackedBytes: opts.MaxUntrackedBytes,
		MaxRecheckBytes: opts.MaxRecheckBytes}
	common, err := b.discover(ctx)
	if err != nil {
		return nil, err
	}
	b.Objects = filepath.Join(common, "objects")

	g := b.git()
	if sparse, _ := g.run(ctx, nil, "config", "--bool", "core.sparseCheckout"); strings.TrimSpace(string(sparse)) == "true" {
		return nil, ErrSparse
	}

	if b.Head, err = g.head(ctx); err != nil {
		return nil, err
	}
	if b.Attributes, err = b.attributes(ctx, g, opts.TaskBase, opts.Attributes); err != nil {
		return nil, err
	}
	g.attrs = b.Attributes

	reused, err := b.loadIndex(ctx, opts.Index)
	if err != nil {
		return nil, err
	}

	var links []string
	if b.Nested, links, err = g.untracked(ctx, b.maxFiles(), b.maxBytes()); err != nil {
		return nil, err
	}
	start, err := g.snapshot(ctx, b.Nested, links)
	if err == nil && reused {
		// write-tree trusts the index's cached trees without checking that their objects exist
		_, err = g.run(ctx, nil, "ls-tree", "-r", "-d", "--object-only", start)
	}
	if err != nil && reused {
		// a reused index may point at uncommitted contents kept only in an earlier run's private objects
		if err = b.resetIndex(ctx, g); err == nil {
			start, err = g.snapshot(ctx, b.Nested, links)
		}
	}
	if err != nil {
		return nil, err
	}
	// the saved index is a cache: a lost save (Windows refuses a rename over an open file) costs the next run a rehash
	_ = saveIndex(g.index, opts.Index)

	if b.Head != "" {
		if b.HeadTree, err = g.revParse(ctx, b.Head+"^{tree}"); err != nil {
			return nil, err
		}
	}
	b.Info = hashInfo(common)
	if err := b.snapshotStore(ctx); err != nil {
		return nil, err
	}

	if b.Ignored, err = b.snapshotIgnored(ctx, g); err != nil {
		return nil, err
	}
	if b.InPlace {
		if err := b.snapshotStaged(ctx); err != nil {
			return nil, err
		}
	}

	switch {
	case opts.TaskBase != nil && opts.Start != "" && opts.Start != opts.TaskBase.Commit:
		b.Tree, b.Commit, b.Revision = opts.TaskBase.Tree, opts.TaskBase.Commit, opts.Start+"+uncommitted"
	case opts.TaskBase != nil:
		b.Tree, b.Commit, b.Revision = opts.TaskBase.Tree, opts.TaskBase.Commit, opts.TaskBase.Commit
	case b.Head == "":
		b.Tree, b.Revision = start, "uncommitted"
	case start != b.HeadTree:
		b.Tree, b.Revision = start, b.Head+"+uncommitted"
	default:
		b.Tree, b.Revision = start, b.Head
	}
	return b, nil
}

// Snapshot commits the folder's uncommitted files on top of HEAD into opts.BaseStore only, never into the repository
func Snapshot(ctx context.Context, opts Opts) (c Commit, head string, err error) {
	if opts.BaseStore == "" {
		return Commit{}, "", errors.New("snapshot: no store")
	}
	objects := filepath.Join(opts.BaseStore, "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return Commit{}, "", fmt.Errorf("make snapshot store: %w", err)
	}
	tmp, err := os.MkdirTemp(opts.BaseStore, "snapshot-")
	if err != nil {
		return Commit{}, "", fmt.Errorf("make snapshot dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	b := &Base{Dir: opts.Dir, MaxUntrackedFiles: opts.MaxUntrackedFiles, MaxUntrackedBytes: opts.MaxUntrackedBytes}
	common, err := b.discover(ctx)
	if err != nil {
		return Commit{}, "", err
	}
	g := &gitCmd{dir: opts.Dir, gitDir: b.GitDir, hooks: filepath.Join(tmp, "hooks"), index: filepath.Join(tmp, "index"),
		objects: objects, repo: filepath.Join(common, "objects")}
	if sparse, _ := g.run(ctx, nil, "config", "--bool", "core.sparseCheckout"); strings.TrimSpace(string(sparse)) == "true" {
		return Commit{}, "", ErrSparse
	}

	if head, err = g.revParse(ctx, "HEAD^{commit}"); err != nil {
		return Commit{}, "", err
	}
	headTree, err := g.revParse(ctx, head+"^{tree}")
	if err != nil {
		return Commit{}, "", err
	}
	if _, err := g.run(ctx, nil, "read-tree", head); err != nil {
		return Commit{}, "", err
	}
	g.attrs = cmp.Or(opts.Attributes, headTree)

	nested, links, err := g.untracked(ctx, b.maxFiles(), b.maxBytes())
	if err != nil {
		return Commit{}, "", err
	}
	tree, err := g.snapshot(ctx, nested, links)
	if err != nil {
		return Commit{}, "", err
	}
	if tree == headTree {
		return Commit{Commit: head, Tree: tree}, head, nil
	}

	g.env = []string{"GIT_AUTHOR_NAME=" + defaultName, "GIT_AUTHOR_EMAIL=" + defaultEmail,
		"GIT_COMMITTER_NAME=" + defaultName, "GIT_COMMITTER_EMAIL=" + defaultEmail}
	out, err := g.run(ctx, nil, "commit-tree", "--no-gpg-sign", "-p", head, "-m", snapshotMessage, tree)
	if err != nil {
		return Commit{}, "", err
	}
	return Commit{Commit: strings.TrimSpace(string(out)), Tree: tree}, head, nil
}

func (b *Base) End(ctx context.Context) (*Set, error) {
	g := b.git()

	nested, links, err := g.untracked(ctx, b.maxFiles(), b.maxBytes())
	if err != nil {
		return nil, err
	}
	end, err := g.snapshot(ctx, nested, links)
	if err != nil {
		return nil, err
	}

	store := filepath.Join(b.Private, verifiedDir)
	set := &Set{Tree: end, base: b, store: store, from: b.Tree, modes: map[string]modePair{}, diffs: map[string]lineDiff{}}
	if set.Head, err = g.head(ctx); err != nil {
		return nil, err
	}
	if b.Branch != "" {
		tip, err := g.revParse(ctx, "refs/heads/"+b.Branch+"^{commit}")
		if err != nil {
			return nil, fmt.Errorf("read the task branch: %w", err)
		}
		// a detached or switched HEAD would hide the task branch's commits
		if tip != set.Head {
			set.Head = tip
			set.Info = append(set.Info, "HEAD")
		}
	}

	o, err := g.openVerified(ctx, store)
	if err != nil {
		return nil, err
	}
	defer o.close()
	if b.MaxRecheckBytes > 0 {
		o.recheckLeft = b.MaxRecheckBytes
	}

	if b.Commit != "" {
		tree, err := o.commitTree(b.Commit)
		if err != nil {
			return nil, err
		}
		if tree != b.Tree {
			o.mark("", b.Commit)
		}
	}

	if err := o.keep(b.Tree); err != nil {
		return nil, err
	}
	if err := o.keep(end); err != nil {
		return nil, err
	}
	blobs := map[string]blobPair{}
	if err := o.walk(b.Tree, end, "", blobs); err != nil {
		return nil, err
	}
	files, err := listing(g, o).files(ctx, b.Tree, end)
	if err != nil {
		return nil, err
	}
	set.order = slices.Clone(files)
	b.recount(o, files, blobs, set.diffs)

	if files, err = b.addBranchCommits(ctx, g, o, files, set); err != nil {
		return nil, err
	}
	if files, err = b.compareIgnored(ctx, g, files, set); err != nil {
		return nil, err
	}
	if err := b.countIgnored(files, set); err != nil {
		return nil, err
	}
	if err := b.checkStaged(ctx, o, set); err != nil {
		return nil, err
	}
	set.State = set.Tree + " " + set.Head + set.State
	set.Files, set.Skipped = cleanPaths(files)
	set.Tampered = o.tampered

	for _, n := range nested {
		if !slices.Contains(b.Nested, n) {
			set.Nested = append(set.Nested, strings.ToValidUTF8(n, "�"))
		}
	}

	common := filepath.Dir(b.Objects)
	now := hashInfo(common)
	for _, name := range infoFiles {
		if now[name] != b.Info[name] {
			set.Info = append(set.Info, name)
		}
	}
	return set, nil
}

func (b *Base) ReadBase(ctx context.Context, path string) ([]byte, error) {
	return b.ReadAt(ctx, b.Tree, path)
}

// the tree git reads .gitattributes from: a merge's target, never the merge tree that holds the source's side
func (b *Base) ReadCommitted(ctx context.Context, path string) ([]byte, error) {
	return b.ReadAt(ctx, b.Attributes, path)
}

func (b *Base) ReadAt(ctx context.Context, tree, path string) ([]byte, error) {
	o, err := b.git().openObjects(ctx)
	if err != nil {
		return nil, err
	}
	defer o.close()

	return o.readBlob(tree, path)
}

type TreeLinks struct {
	o    *objects
	tree string
}

func (b *Base) OpenLinks(ctx context.Context, tree string) (*TreeLinks, error) {
	o, err := b.git().openObjects(ctx)
	if err != nil {
		return nil, err
	}
	return &TreeLinks{o: o, tree: tree}, nil
}

func (l *TreeLinks) Target(path string) (string, bool) {
	mode, _, ok, err := l.o.entry(l.tree, path)
	if err != nil || !ok || mode != ModeLink {
		return "", false
	}

	data, err := l.o.readBlob(l.tree, path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func (l *TreeLinks) Close() {
	l.o.close()
}

func (b *Base) recount(o *objects, files []File, blobs map[string]blobPair, diffs map[string]lineDiff) {
	for i := range files {
		f := &files[i]
		f.Mode = blobs[f.Path].newMode
		pair := blobPair{old: blobs[f.Path].old, new: blobs[f.Path].new}
		if f.OldPath != "" {
			pair.old = blobs[f.OldPath].old
		}

		if o.bad[pair.old] || o.bad[pair.new] {
			f.Added, f.Removed, f.Binary = 0, 0, true
			continue
		}
		if !f.Binary || pair == (blobPair{}) {
			continue
		}

		if d, ok := o.recheck(pair.old, pair.new); ok {
			f.Added, f.Removed, f.Binary = d.added, d.removed, false
			diffs[f.Path] = d
		}
	}
}

func (b *Base) addBranchCommits(ctx context.Context, g *gitCmd, o *objects, files []File, set *Set) ([]File, error) {
	if set.Head == "" || (b.Commit == "" && set.Head == b.Head) || (b.Start != "" && set.Head == b.Start) {
		return files, nil
	}

	headTree, err := o.commitTree(set.Head)
	if err != nil {
		return nil, err
	}

	from, err := b.branchStart(ctx, g, o)
	if err != nil {
		return nil, err
	}
	if err := o.keep(from); err != nil {
		return nil, err
	}
	if err := o.keep(headTree); err != nil {
		return nil, err
	}
	if err := o.walk(from, headTree, "", map[string]blobPair{}); err != nil {
		return nil, err
	}
	committed, err := listing(g, o).names(ctx, from, headTree)
	if err != nil || len(committed) == 0 {
		return files, err
	}

	if err := o.walk(set.Tree, headTree, "", map[string]blobPair{}); err != nil {
		return nil, err
	}
	onDisk, err := listing(g, o).names(ctx, set.Tree, headTree)
	if err != nil {
		return nil, err
	}

	listed := map[string]bool{}
	for _, f := range files {
		listed[f.Path] = true
		if f.OldPath != "" {
			listed[f.OldPath] = true
		}
	}

	missing := map[string]bool{}
	for _, p := range committed {
		if slices.Contains(onDisk, p) {
			set.Diverged = append(set.Diverged, strings.ToValidUTF8(p, "�"))
		}
		if !listed[p] {
			missing[p] = true
		}
	}
	if len(missing) == 0 {
		return files, nil
	}

	blobs := map[string]blobPair{}
	if err := o.walk(b.Tree, headTree, "", blobs); err != nil {
		return nil, err
	}
	tipFiles, err := listing(g, o).files(ctx, b.Tree, headTree)
	if err != nil {
		return nil, err
	}

	var tipOnly []File
	for _, f := range tipFiles {
		if missing[f.Path] || (f.OldPath != "" && missing[f.OldPath]) {
			tipOnly = append(tipOnly, f)
		}
	}
	b.recount(o, tipOnly, blobs, set.diffs)
	set.addTipOnly(o, tipOnly, blobs)

	files = append(files, tipOnly...)
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

func (b *Base) branchStart(ctx context.Context, g *gitCmd, o *objects) (string, error) {
	switch {
	case b.Start != "":
		return o.commitTree(b.Start)
	case b.Commit != "":
		return b.Tree, nil
	case b.HeadTree != "":
		return b.HeadTree, nil
	}
	return g.emptyTree(ctx)
}

// a tampered object never enters the verified store; the review is flagged and git lists it from the shared one
func listing(g *gitCmd, o *objects) *gitCmd {
	if len(o.tampered) > 0 {
		return g
	}
	return g.verified(o.store)
}

func (s *Set) addTipOnly(o *objects, files []File, blobs map[string]blobPair) {
	for _, f := range files {
		pair := blobs[f.Path]
		if f.OldPath != "" {
			pair.old, pair.oldMode = blobs[f.OldPath].old, blobs[f.OldPath].oldMode
		}
		s.modes[f.Path] = modePair{old: pair.oldMode, new: pair.newMode}

		if _, done := s.diffs[f.Path]; !done && !f.Binary && (pair.old != "" || pair.new != "") {
			if d, ok := o.recheck(pair.old, pair.new); ok {
				s.diffs[f.Path] = d
			}
		}
	}
	s.extra = append(s.extra, files...)
}

func (b *Base) discover(ctx context.Context) (string, error) {
	g := b.git()
	g.objects = ""

	if b.GitDir == "" {
		prefix, err := g.run(ctx, nil, "rev-parse", "--show-prefix")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(prefix)) != "" {
			return "", ErrNotTop
		}

		out, err := g.run(ctx, nil, "rev-parse", "--path-format=absolute", "--git-dir")
		if err != nil {
			return "", err
		}
		b.GitDir = strings.TrimSpace(string(out))
		g.gitDir = b.GitDir
	}

	out, err := g.run(ctx, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (b *Base) maxFiles() int {
	if b.MaxUntrackedFiles > 0 {
		return b.MaxUntrackedFiles
	}
	return maxUntrackedFiles
}

func (b *Base) maxBytes() int64 {
	if b.MaxUntrackedBytes > 0 {
		return b.MaxUntrackedBytes
	}
	return maxUntrackedBytes
}

func (b *Base) attributes(ctx context.Context, g *gitCmd, task *Commit, from string) (string, error) {
	switch {
	case from != "":
		return g.revParse(ctx, from+"^{tree}")
	case task != nil:
		return task.Tree, nil
	case b.Head != "":
		return g.revParse(ctx, b.Head+"^{tree}")
	}
	return g.emptyTree(ctx)
}

func (b *Base) git() *gitCmd {
	return &gitCmd{
		dir:     b.Dir,
		gitDir:  b.GitDir,
		hooks:   filepath.Join(b.Private, "hooks"),
		objects: filepath.Join(b.Private, "objects"),
		repo:    b.Objects,
		index:   filepath.Join(b.Private, "index"),
		alts:    storeObjects(b.BaseStore),
		attrs:   b.Attributes,
		onRead:  b.onRead,
	}
}

func hashInfo(common string) map[string]string {
	sums := map[string]string{}
	for _, name := range infoFiles {
		data, err := os.ReadFile(filepath.Join(common, filepath.FromSlash(name)))
		if err != nil {
			sums[name] = ""
			continue
		}
		sum := sha256.Sum256(data)
		sums[name] = hex.EncodeToString(sum[:])
	}
	return sums
}

func storeObjects(stores ...string) []string {
	var dirs []string
	for _, s := range stores {
		if s != "" {
			dirs = append(dirs, filepath.Join(s, "objects"))
		}
	}
	return dirs
}

func IncludedConfigs(ctx context.Context, folder string) ([]string, error) {
	if _, err := os.Lstat(filepath.Join(folder, ".git")); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	list := func(source ...string) ([]byte, error) {
		args := slices.Concat([]string{"-C", folder}, Forced(os.DevNull), ExplicitBare(), []string{"config"}, source,
			[]string{"--show-origin", "--null", "--list"})
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = Environ()
		cmd.WaitDelay = time.Second
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		listed, err := cmd.Output()
		if err != nil {
			return nil, gitError("config", err, stderr.String())
		}
		return listed, nil
	}
	out, err := list("--local", "--includes")
	if err != nil {
		return nil, err
	}
	if worktreeConfig(out) {
		worktree, err := list("--worktree", "--includes")
		if err != nil {
			return nil, err
		}
		out = append(out, worktree...)
	}

	abs := func(base, path string) string {
		if filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
		if path != "" && os.IsPathSeparator(path[0]) {
			return filepath.Join(filepath.VolumeName(folder), path)
		}
		return filepath.Join(base, path)
	}
	home, _ := os.UserHomeDir()

	var files []string
	read := map[string]bool{}
	collect := func(listed []byte) {
		fields := strings.Split(string(listed), "\x00")
		for i := 0; i+1 < len(fields); i += 2 {
			origin, ok := strings.CutPrefix(fields[i], "file:")
			if !ok {
				continue
			}
			origin = abs(folder, origin)
			files = appendPath(files, origin)
			read[origin] = true

			key, value, _ := strings.Cut(fields[i+1], "\n")
			include := key == "include.path" || strings.HasPrefix(key, "includeif.") && strings.HasSuffix(key, ".path")
			if !include {
				continue
			}
			if rest, ok := strings.CutPrefix(value, "~/"); ok && home != "" {
				value = filepath.Join(home, rest)
			}
			if value != "" && !strings.HasPrefix(value, "%(prefix)") {
				files = appendPath(files, abs(filepath.Dir(origin), value))
			}
		}
	}
	collect(out)

	// git never reads a file behind an includeIf that is false here, yet a copy or another branch can make it true
	for i := 0; i < len(files); i++ {
		if read[files[i]] {
			continue
		}
		read[files[i]] = true
		if _, err := os.Stat(files[i]); errors.Is(err, os.ErrNotExist) {
			continue
		}
		listed, err := list("--file", files[i])
		if err != nil {
			return nil, err
		}
		collect(listed)
	}
	return files, nil
}

func worktreeConfig(listed []byte) bool {
	on := false
	for _, field := range strings.Split(string(listed), "\x00") {
		key, value, ok := strings.Cut(field, "\n")
		if ok && strings.EqualFold(key, "extensions.worktreeConfig") {
			on = slices.Contains([]string{"true", "yes", "on", "1"}, strings.ToLower(value))
		}
	}
	return on
}

func appendPath(paths []string, path string) []string {
	if slices.Contains(paths, path) {
		return paths
	}
	return append(paths, path)
}
