package changes

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const (
	mergeMessage = "Desklet: a state to apply"
	hashBatch    = 500
	modeFile     = "100644"
	modeExec     = "100755"
)

var ErrNotWritten = errors.New("a written file does not match its object")

type Private struct {
	g     *gitCmd
	store string
	kept  bool
}

type Change struct {
	Path    string
	OldMode string
	NewMode string
	OldID   string
	NewID   string
}

func (c Change) Removed() bool { return c.NewMode == "" }

// OpenPrivate runs git in the working tree dir, writing new objects only into store with the repository's and the
// base stores' as alternates; git reads .gitattributes only from the attrs tree-ish, the empty tree when it is empty
func OpenPrivate(ctx context.Context, dir, store, attrs string, bases ...string) (*Private, error) {
	for _, sub := range []string{"objects", "hooks"} {
		if err := os.MkdirAll(filepath.Join(store, sub), 0o700); err != nil {
			return nil, fmt.Errorf("make private store: %w", err)
		}
	}

	b := &Base{Dir: dir, Private: store}
	common, err := b.discover(ctx)
	if err != nil {
		return nil, err
	}
	b.Objects = filepath.Join(common, "objects")

	g := b.git()
	g.alts = storeObjects(bases...)
	sum := sha256.Sum256([]byte(dir))
	g.index = filepath.Join(store, "index-"+hex.EncodeToString(sum[:8]))
	if attrs == "" {
		attrs, err = g.emptyTree(ctx)
	} else {
		attrs, err = g.revParse(ctx, attrs+"^{tree}")
	}
	if err != nil {
		return nil, err
	}
	g.attrs = attrs
	return &Private{g: g, store: filepath.Join(store, verifiedDir)}, nil
}

func (p *Private) Snapshot(ctx context.Context) (string, error) {
	head, err := p.g.head(ctx)
	if err != nil {
		return "", err
	}
	if sparse, _ := p.g.run(ctx, nil, "config", "--bool", "core.sparseCheckout"); strings.TrimSpace(string(sparse)) == "true" {
		return "", ErrSparse
	}

	read := []string{"read-tree", "--empty"}
	if head != "" {
		read = []string{"read-tree", head}
	}
	if _, err := p.g.run(ctx, nil, read...); err != nil {
		return "", err
	}

	nested, links, err := p.g.untracked(ctx, maxUntrackedFiles, maxUntrackedBytes)
	if err != nil {
		return "", err
	}
	return p.g.snapshot(ctx, nested, links)
}

// Verify re-hashes what differs from the base and copies what matched into the store every later step reads from
func (p *Private) Verify(ctx context.Context, base Commit, trees ...string) ([]Tampered, error) {
	o, err := p.g.openVerified(ctx, p.store)
	if err != nil {
		return nil, err
	}
	defer o.close()

	if err := p.keepAttributes(ctx, o); err != nil {
		return nil, err
	}
	tree, err := o.commitTree(base.Commit)
	if err != nil {
		return nil, err
	}
	if tree != base.Tree {
		o.mark("", base.Commit)
	}

	for _, t := range append([]string{base.Tree}, trees...) {
		if err := o.keep(t); err != nil {
			return nil, err
		}
	}
	for _, t := range trees {
		if err := o.walk(base.Tree, t, "", map[string]blobPair{}); err != nil {
			return nil, err
		}
	}
	return o.tampered, nil
}

func (p *Private) Keep(ctx context.Context, from, to string) error {
	o, err := p.g.openVerified(ctx, p.store)
	if err != nil {
		return err
	}
	defer o.close()

	if err := p.keepAttributes(ctx, o); err != nil {
		return err
	}
	for _, t := range []string{from, to} {
		if err := o.keep(t); err != nil {
			return err
		}
	}
	if err := o.walk(from, to, "", map[string]blobPair{}); err != nil {
		return err
	}
	if len(o.tampered) > 0 {
		return fmt.Errorf("%w: %s", ErrTampered, o.tampered[0].Object)
	}
	return nil
}

// a git reading only verified objects would find no .gitattributes and silently apply none of the person's
func (p *Private) keepAttributes(ctx context.Context, o *objects) error {
	if p.kept {
		return nil
	}
	out, err := p.g.trees().run(ctx, nil, "ls-tree", "-r", "-z", "--name-only", "--full-tree", p.g.attrs)
	if err != nil {
		return err
	}

	for _, name := range splitZ(out) {
		if name != ".gitattributes" && !strings.HasSuffix(name, "/.gitattributes") {
			continue
		}
		mode, id, ok, err := o.entry(p.g.attrs, name)
		if err != nil {
			return err
		}
		if ok && regular(mode) {
			if err := o.blob(id, name); err != nil {
				return err
			}
		}
	}
	p.kept = true
	return nil
}

func (p *Private) Commit(ctx context.Context, tree, parent string) (string, error) {
	g := p.g.verified(p.store)
	g.env = p.g.identity(ctx)
	out, err := g.run(ctx, nil, "commit-tree", "--no-gpg-sign", "-p", parent, "-m", mergeMessage, tree)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (p *Private) Merge(ctx context.Context, base, ours, theirs string) (tree string, conflicts []string, err error) {
	out, err := p.g.verified(p.store).run(ctx, nil, "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages",
		"--merge-base", base, ours, theirs)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return "", nil, err
	}

	fields := splitZ(out)
	if len(fields) == 0 {
		return "", nil, fmt.Errorf("git merge-tree: no tree in %q", out)
	}
	if err == nil {
		return fields[0], nil, nil
	}
	for _, f := range fields[1:] {
		if f != "" {
			conflicts = append(conflicts, f)
		}
	}
	return fields[0], conflicts, nil
}

func (p *Private) Diff(ctx context.Context, from, to string) ([]Change, error) {
	out, err := p.g.verified(p.store).run(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--raw", from, to)
	if err != nil {
		return nil, err
	}

	fields := splitZ(out)
	var list []Change
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) < 5 {
			return nil, fmt.Errorf("git diff-tree: bad line %q", fields[i])
		}
		list = append(list, Change{Path: fields[i+1], OldMode: emptyIfZero(meta[0]), NewMode: emptyIfZero(meta[1]),
			OldID: emptyIfZero(meta[2]), NewID: emptyIfZero(meta[3])})
	}
	return list, nil
}

func emptyIfZero(v string) string {
	if strings.Trim(v, "0") == "" {
		return ""
	}
	return v
}

// Checkout writes one side's verified objects through a private index, never touching HEAD or the index
func (p *Private) Checkout(ctx context.Context, files []Change, old bool) error {
	var info, paths bytes.Buffer
	var written []Change
	perms := map[string]os.FileMode{}
	for _, c := range files {
		mode, id, from := c.NewMode, c.NewID, c.OldMode
		if old {
			mode, id, from = c.OldMode, c.OldID, c.NewMode
		}
		if mode == "" || mode == modeGitlink {
			continue
		}
		if perm, ok := p.perm(c.Path, from, mode); ok {
			perms[c.Path] = perm
		}
		fmt.Fprintf(&info, "%s %s\t%s\x00", mode, id, c.Path)
		paths.WriteString(c.Path)
		paths.WriteByte(0)
		written = append(written, Change{Path: c.Path, NewMode: mode, NewID: id})
	}
	if len(written) == 0 {
		return nil
	}

	g := p.g.verified(p.store)
	g.index = p.g.index + ".checkout"
	defer os.Remove(g.index)

	if _, err := g.run(ctx, info.Bytes(), "update-index", "--add", "-z", "--index-info"); err != nil {
		return err
	}
	if _, err := g.run(ctx, paths.Bytes(), "-c", "core.protectHFS=true", "-c", "core.protectNTFS=true",
		"checkout-index", "-f", "-z", "--stdin"); err != nil {
		return err
	}
	if err := p.restorePerms(perms); err != nil {
		return err
	}
	return p.rehash(ctx, g, written)
}

func regular(mode string) bool { return mode == modeFile || mode == modeExec }

// perm is what a regular file keeps of its permission bits once git rewrites it with its own 0644 or 0755
func (p *Private) perm(path, from, to string) (os.FileMode, bool) {
	if !regular(from) || !regular(to) {
		return 0, false
	}
	fi, err := os.Lstat(filepath.Join(p.g.dir, filepath.FromSlash(path)))
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}

	perm := fi.Mode().Perm()
	switch {
	case from == to:
		return perm, true
	case to == modeExec:
		return perm | (perm&0o444)>>2, true
	default:
		return perm &^ 0o111, true
	}
}

func (p *Private) restorePerms(perms map[string]os.FileMode) error {
	for path, perm := range perms {
		full := filepath.Join(p.g.dir, filepath.FromSlash(path))
		fi, err := os.Lstat(full)
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrNotWritten, path)
		}
		if fi.Mode().Perm() == perm {
			continue
		}
		if err := os.Chmod(full, perm); err != nil {
			return fmt.Errorf("keep file mode: %w", err)
		}
	}
	return nil
}

func (p *Private) rehash(ctx context.Context, g *gitCmd, written []Change) error {
	format, err := p.g.objectFormat(ctx)
	if err != nil {
		return err
	}
	newHash, err := hashFor(format)
	if err != nil {
		return err
	}

	var files []Change
	for _, c := range written {
		if c.NewMode != ModeLink {
			files = append(files, c)
			continue
		}
		target, err := linkContent(filepath.Join(g.dir, filepath.FromSlash(c.Path)))
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrNotWritten, c.Path, err)
		}
		h := newHash()
		fmt.Fprintf(h, "blob %d\x00%s", len(target), target)
		if hex.EncodeToString(h.Sum(nil)) != c.NewID {
			return fmt.Errorf("%w: %s", ErrNotWritten, c.Path)
		}
	}

	for chunk := range slices.Chunk(files, hashBatch) {
		args := []string{"hash-object", "--"}
		for _, c := range chunk {
			args = append(args, c.Path)
		}
		out, err := g.run(ctx, nil, args...)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotWritten, err)
		}
		ids := strings.Fields(string(out))
		for i, c := range chunk {
			if i >= len(ids) || ids[i] != c.NewID {
				return fmt.Errorf("%w: %s", ErrNotWritten, c.Path)
			}
		}
	}
	return nil
}

// with core.symlinks off, git writes a link as a plain file that holds the target
func linkContent(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return os.ReadFile(path)
	}
	target, err := os.Readlink(path)
	return []byte(target), err
}

// Export copies into the repository only the verified or base-store objects the tree reaches that it lacks; never a
// commit
func (p *Private) Export(ctx context.Context, tree string) error {
	format, err := p.g.objectFormat(ctx)
	if err != nil {
		return err
	}
	newHash, err := hashFor(format)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(p.g.repo)
	if err != nil {
		return fmt.Errorf("open object store: %w", err)
	}
	defer root.Close()

	repo := p.g.trees()
	repo.objects, repo.alts = "", nil
	level := []treeEntry{{mode: modeTree, id: tree}}
	seen := map[string]bool{tree: true}
	for len(level) > 0 {
		missing, err := lacking(ctx, repo, level)
		if err != nil {
			return err
		}

		var next []treeEntry
		for _, e := range missing {
			entries, err := p.exportEntry(root, e, newHash().Size())
			if err != nil {
				return err
			}
			for _, sub := range entries {
				if sub.mode != modeGitlink && !seen[sub.id] {
					seen[sub.id] = true
					next = append(next, sub)
				}
			}
		}
		level = next
	}
	return nil
}

func lacking(ctx context.Context, repo *gitCmd, list []treeEntry) ([]treeEntry, error) {
	var in bytes.Buffer
	for _, e := range list {
		in.WriteString(e.id + "\n")
	}
	out, err := repo.run(ctx, in.Bytes(), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(list) {
		return nil, fmt.Errorf("cat-file: %d answers for %d objects", len(lines), len(list))
	}
	var missing []treeEntry
	for i, line := range lines {
		if strings.HasSuffix(line, " missing") {
			missing = append(missing, list[i])
		}
	}
	return missing, nil
}

func (p *Private) exportEntry(root *os.Root, e treeEntry, idLen int) ([]treeEntry, error) {
	if len(e.id) < 3 {
		return nil, fmt.Errorf("bad object id %q", e.id)
	}
	src := p.objectPath(e.id)
	typ, data, err := readLoose(src, e.mode == modeTree)
	if err != nil {
		return nil, err
	}
	want := "blob"
	if e.mode == modeTree {
		want = "tree"
	}
	if typ != want {
		return nil, fmt.Errorf("object %s is a %s, not a %s", e.id, typ, want)
	}

	if err := exportObject(root, src, e.id[:2], e.id[2:]); err != nil {
		return nil, err
	}
	if e.mode != modeTree {
		return nil, nil
	}
	return parseTree(data, idLen)
}

func (p *Private) objectPath(id string) string {
	verified := filepath.Join(p.store, id[:2], id[2:])
	if _, err := os.Lstat(verified); err == nil {
		return verified
	}
	for _, dir := range p.g.alts {
		path := filepath.Join(dir, id[:2], id[2:])
		if _, err := os.Lstat(path); err == nil {
			return path
		}
	}
	return verified
}

func readLoose(path string, body bool) (typ string, data []byte, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, fmt.Errorf("object %s is missing", filepath.Base(filepath.Dir(path))+filepath.Base(path))
	}
	if err != nil {
		return "", nil, fmt.Errorf("read verified object: %w", err)
	}
	defer f.Close()

	zr, err := zlib.NewReader(f)
	if err != nil {
		return "", nil, fmt.Errorf("read verified object: %w", err)
	}
	defer zr.Close()

	r := bufio.NewReader(zr)
	header, err := r.ReadString(0)
	if err != nil {
		return "", nil, fmt.Errorf("read verified object: %w", err)
	}
	typ, _, _ = strings.Cut(header, " ")
	if !body {
		return typ, nil, nil
	}
	if data, err = io.ReadAll(r); err != nil {
		return "", nil, fmt.Errorf("read verified object: %w", err)
	}
	return typ, data, nil
}

func exportObject(root *os.Root, src, fan, name string) error {
	dst := filepath.Join(fan, name)
	if _, err := root.Lstat(dst); err == nil {
		return nil
	}

	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read verified object: %w", err)
	}
	if err := root.MkdirAll(fan, 0o755); err != nil {
		return fmt.Errorf("make object dir: %w", err)
	}

	tmp := filepath.Join(fan, "tmp_obj_desklet_"+name)
	if err := root.WriteFile(tmp, data, 0o444); err != nil {
		return fmt.Errorf("write object: %w", err)
	}
	if err := root.Rename(tmp, dst); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("write object: %w", err)
	}
	return nil
}
