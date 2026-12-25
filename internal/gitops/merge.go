package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	KindText    = "text"
	KindBinary  = "binary"
	KindDeleted = "deleted"
	KindLarge   = "large"

	EOLLF    = "lf"
	EOLCRLF  = "crlf"
	EOLMixed = "mixed"

	TakeTarget = "target"
	TakeSource = "source"
	TakeResult = "result"

	maxTextFile = 1 << 20
	maxSetBytes = 16 << 20
)

var (
	ErrOutsideSet  = errors.New("the path is not in the conflict set")
	ErrUnresolved  = errors.New("a conflicted path has no resolution")
	ErrNoResult    = errors.New("a resolved text has no result")
	utf8BOM        = []byte{0xEF, 0xBB, 0xBF}
	errMergeOutput = errors.New("git merge-tree: unexpected output")
)

type ExtraCommitsError struct {
	Count      int
	BaseBranch string
}

func (e *ExtraCommitsError) Error() string {
	return fmt.Sprintf("the copy holds %d commits the target does not have; it started on %s", e.Count, e.BaseBranch)
}

type MergeSpec struct {
	Repo    string
	Target  string
	Source  string
	Message string
	// a task delivery brings exactly one commit, the task commit
	Task       bool
	BaseBranch string
	NewBranch  bool
	// the pull request head the copy started from: its commits are already on the remote branch
	Upstream string
}

type MergeResult struct {
	Old         string
	New         string
	FastForward bool
	AtNew       bool
	Conflicts   *Conflicts
}

type Side struct {
	Mode string
	ID   string
	Size int64
}

type ConflictFile struct {
	Path   string
	Kind   string
	EOL    string
	BOM    bool
	Base   Side
	Target Side
	Source Side
}

type Conflicts struct {
	Target string
	Source string
	Tree   string
	Files  []ConflictFile
}

func (g *Git) Merge(ctx context.Context, m MergeSpec) (MergeResult, error) {
	if deskletBranch(m.Target) {
		return MergeResult{}, fmt.Errorf("%w: %q", ErrBadBranch, m.Target)
	}

	unlock := g.lock(m.Repo)
	defer unlock()

	if m.NewBranch {
		if err := g.createBranch(ctx, m.Repo, m.Target, m.Source); err != nil {
			return MergeResult{}, err
		}
		return MergeResult{New: m.Source, FastForward: true, AtNew: true}, nil
	}

	old, err := g.Resolve(ctx, m.Repo, m.Target)
	if err != nil {
		return MergeResult{}, err
	}
	if in, err := g.ancestor(ctx, m.Repo, m.Source, old); err != nil || in {
		return MergeResult{Old: old, New: old, AtNew: true}, err
	}

	if m.Task {
		args := []string{"rev-list", "--count", "--end-of-options", old + ".." + m.Source}
		if m.Upstream != "" {
			args = append(args, "^"+m.Upstream)
		}
		out, err := g.run(ctx, m.Repo, args...)
		if err != nil {
			return MergeResult{}, err
		}
		if n, _ := strconv.Atoi(out); n != 1 {
			return MergeResult{}, &ExtraCommitsError{Count: n, BaseBranch: m.BaseBranch}
		}
	}

	if ff, err := g.ancestor(ctx, m.Repo, old, m.Source); err != nil || ff {
		return MergeResult{Old: old, New: m.Source, FastForward: true}, err
	}

	tree, stages, err := g.mergeTree(ctx, m.Repo, nil, old, m.Source)
	if err != nil {
		return MergeResult{}, err
	}
	if len(stages) > 0 {
		set, err := g.conflictSet(ctx, m.Repo, nil, stages)
		if err != nil {
			return MergeResult{}, err
		}
		set.Target, set.Source, set.Tree = old, m.Source, tree
		return MergeResult{Old: old, Conflicts: set}, nil
	}

	sha, err := g.commitTree(ctx, m.Repo, tree, []string{old, m.Source}, messageText(m.Message))
	if err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Old: old, New: sha}, nil
}

func (g *Git) Blob(ctx context.Context, repo, id string) ([]byte, error) {
	out, err := g.exec(ctx, repo, call{raw: true}, "cat-file", "blob", id)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

func (g *Git) ancestor(ctx context.Context, repo, a, b string) (bool, error) {
	_, err := g.run(ctx, repo, "merge-base", "--is-ancestor", "--end-of-options", a, b)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

type stage struct {
	path string
	n    int
	side Side
}

func (g *Git) mergeTree(ctx context.Context, repo string, env []string, ours, theirs string) (string, []stage, error) {
	// the source's own .gitattributes must not pick one of the person's merge drivers
	env = append(slices.Clip(env), "GIT_ATTR_SOURCE="+ours)
	out, err := g.exec(ctx, repo, call{raw: true, env: env}, "merge-tree", "--write-tree", "-z", "--no-messages",
		"--end-of-options", ours, theirs)
	if err != nil && exitCode(err) != 1 {
		return "", nil, err
	}

	fields := strings.Split(out, "\x00")
	if fields[0] == "" {
		return "", nil, errMergeOutput
	}
	if err == nil {
		return fields[0], nil, nil
	}

	var stages []stage
	for _, f := range fields[1:] {
		if f == "" {
			break
		}
		meta, path, ok := strings.Cut(f, "\t")
		parts := strings.Fields(meta)
		if !ok || len(parts) != 3 {
			return "", nil, fmt.Errorf("%w: %q", errMergeOutput, f)
		}
		n, _ := strconv.Atoi(parts[2])
		stages = append(stages, stage{path: path, n: n, side: Side{Mode: parts[0], ID: parts[1]}})
	}
	return fields[0], stages, nil
}

func (g *Git) conflictSet(ctx context.Context, repo string, env []string, stages []stage) (*Conflicts, error) {
	set := &Conflicts{}
	index := map[string]int{}
	for _, s := range stages {
		i, ok := index[s.path]
		if !ok {
			i = len(set.Files)
			index[s.path] = i
			set.Files = append(set.Files, ConflictFile{Path: s.path})
		}
		f := &set.Files[i]
		switch s.n {
		case 1:
			f.Base = s.side
		case 2:
			f.Target = s.side
		case 3:
			f.Source = s.side
		}
	}

	// a path both sides renamed away has only its base version and is not in the merged tree
	set.Files = slices.DeleteFunc(set.Files, func(f ConflictFile) bool { return f.Target.Mode == "" && f.Source.Mode == "" })

	budget := int64(0)
	for i := range set.Files {
		if err := g.classify(ctx, repo, env, &set.Files[i], &budget); err != nil {
			return nil, err
		}
	}
	return set, nil
}

func (g *Git) classify(ctx context.Context, repo string, env []string, f *ConflictFile, budget *int64) error {
	sides := []*Side{&f.Base, &f.Target, &f.Source}
	total := int64(0)
	for _, s := range sides {
		if s.Mode == "" || s.Mode == modeGitlink {
			continue
		}
		out, err := g.exec(ctx, repo, call{env: env}, "cat-file", "-s", s.ID)
		if err != nil {
			return err
		}
		if s.Size, err = strconv.ParseInt(out, 10, 64); err != nil {
			return fmt.Errorf("git cat-file: size %q: %w", out, err)
		}
		total += s.Size
	}

	switch {
	case f.Target.Mode == "" || f.Source.Mode == "":
		f.Kind = KindDeleted
		return nil
	case !regularMode(f.Target.Mode) || !regularMode(f.Source.Mode) || f.Base.Mode != "" && !regularMode(f.Base.Mode):
		f.Kind = KindBinary
		return nil
	case f.Base.Size > maxTextFile || f.Target.Size > maxTextFile || f.Source.Size > maxTextFile:
		f.Kind = KindLarge
		return nil
	}

	var target []byte
	for _, s := range sides {
		if s.Mode == "" {
			continue
		}
		data, err := g.exec(ctx, repo, call{raw: true, env: env}, "cat-file", "blob", s.ID)
		if err != nil {
			return err
		}
		if !utf8.ValidString(data) || strings.ContainsRune(data, 0) {
			f.Kind = KindBinary
			return nil
		}
		if s == &f.Target {
			target = []byte(data)
		}
	}

	if *budget+total > g.budget {
		f.Kind = KindLarge
		return nil
	}

	f.Kind = KindText
	f.EOL = lineEnding(target)
	f.BOM = bytes.HasPrefix(target, utf8BOM)
	*budget += total
	return nil
}

const (
	modeGitlink = "160000"
	modeFile    = "100644"
	modeExec    = "100755"
)

func regularMode(m string) bool { return m == modeFile || m == modeExec }

func lineEnding(data []byte) string {
	crlf := bytes.Count(data, []byte("\r\n"))
	lf := bytes.Count(data, []byte("\n")) - crlf
	switch {
	case crlf > 0 && lf > 0:
		return EOLMixed
	case crlf > 0:
		return EOLCRLF
	case lf > 0:
		return EOLLF
	}
	return ""
}

func encode(data []byte, eol string, bom bool) []byte {
	data = bytes.TrimPrefix(data, utf8BOM)
	switch eol {
	case EOLLF:
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	case EOLCRLF:
		data = bytes.ReplaceAll(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
	}
	if bom {
		data = append(append([]byte{}, utf8BOM...), data...)
	}
	return data
}

type Resolution struct {
	Take    map[string]string
	Results map[string][]byte
	Message string
}

func (g *Git) WriteResolution(ctx context.Context, repo string, set *Conflicts, r Resolution) (string, error) {
	files := map[string]ConflictFile{}
	for _, f := range set.Files {
		files[f.Path] = f
	}
	for path := range r.Take {
		if _, ok := files[path]; !ok {
			return "", fmt.Errorf("%w: %s", ErrOutsideSet, path)
		}
	}

	unlock := g.lock(repo)
	defer unlock()

	var info bytes.Buffer
	for _, f := range set.Files {
		side, err := g.resolved(ctx, repo, f, r)
		if err != nil {
			return "", err
		}
		if side.Mode == "" {
			side = Side{Mode: "0", ID: strings.Repeat("0", max(len(f.Target.ID), len(f.Source.ID)))}
		}
		fmt.Fprintf(&info, "%s %s\t%s\x00", side.Mode, side.ID, f.Path)
	}

	dir, err := os.MkdirTemp("", "desklet-resolution-")
	if err != nil {
		return "", fmt.Errorf("make resolution index: %w", err)
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := g.exec(ctx, repo, call{env: env}, "read-tree", "--end-of-options", set.Tree); err != nil {
		return "", err
	}
	if _, err := g.exec(ctx, repo, call{env: env, stdin: info.Bytes()}, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := g.exec(ctx, repo, call{env: env}, "write-tree")
	if err != nil {
		return "", err
	}
	return g.commitTree(ctx, repo, tree, []string{set.Target, set.Source}, messageText(r.Message))
}

func (g *Git) resolved(ctx context.Context, repo string, f ConflictFile, r Resolution) (Side, error) {
	switch r.Take[f.Path] {
	case TakeTarget:
		return f.Target, nil
	case TakeSource:
		return f.Source, nil
	case TakeResult:
		data, ok := r.Results[f.Path]
		if f.Kind != KindText || !ok {
			return Side{}, fmt.Errorf("%w: %s", ErrNoResult, f.Path)
		}
		id, err := g.exec(ctx, repo, call{stdin: encode(data, f.EOL, f.BOM)}, "hash-object", "-w", "--no-filters",
			"--stdin")
		return Side{Mode: f.Target.Mode, ID: id}, err
	}
	return Side{}, fmt.Errorf("%w: %s", ErrUnresolved, f.Path)
}
