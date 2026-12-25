package changes

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" //nolint:gosec // git's object ids
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	modeTree    = "40000"
	modeGitlink = "160000"
	ModeLink    = "120000"
	maxRecheck  = 8 << 20
)

var ErrTampered = errors.New("an object does not match its id")

type Tampered struct {
	Path   string
	Object string
}

type treeEntry struct {
	mode, name, id string
}

type blobPair struct {
	old, new         string
	oldMode, newMode string
}

type objects struct {
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	in      io.WriteCloser
	stdout  io.ReadCloser
	out     *bufio.Reader
	stderr  bytes.Buffer
	newHash func() hash.Hash
	store   string
	stored  map[string]bool

	trees    map[string][]treeEntry
	blobs    map[string]bool
	bad      map[string]bool
	tampered []Tampered

	recheckLeft int64
	onRead      func(id, typ string)
}

func (g *gitCmd) objectFormat(ctx context.Context) (string, error) {
	out, err := g.run(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func hashFor(format string) (func() hash.Hash, error) {
	switch format {
	case "sha1":
		return sha1.New, nil
	case "sha256":
		return sha256.New, nil
	}
	return nil, fmt.Errorf("unknown object format %q", format)
}

func (g *gitCmd) openObjects(ctx context.Context) (*objects, error) {
	format, err := g.objectFormat(ctx)
	if err != nil {
		return nil, err
	}

	o := &objects{trees: map[string][]treeEntry{}, blobs: map[string]bool{}, bad: map[string]bool{},
		recheckLeft: maxRecheck, onRead: g.onRead}
	if o.newHash, err = hashFor(format); err != nil {
		return nil, err
	}

	ctx, o.cancel = context.WithTimeout(ctx, gitTimeout)
	o.cmd = g.command(ctx, "cat-file", "--batch")
	o.cmd.Stderr = &o.stderr
	if o.in, err = o.cmd.StdinPipe(); err != nil {
		o.cancel()
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	if o.stdout, err = o.cmd.StdoutPipe(); err != nil {
		o.cancel()
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	if err := o.cmd.Start(); err != nil {
		o.cancel()
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	o.out = bufio.NewReaderSize(o.stdout, 64<<10)
	return o, nil
}

func (g *gitCmd) openVerified(ctx context.Context, store string) (*objects, error) {
	if err := os.MkdirAll(store, 0o700); err != nil {
		return nil, fmt.Errorf("make verified store: %w", err)
	}

	o, err := g.openObjects(ctx)
	if err != nil {
		return nil, err
	}
	o.store, o.stored = store, map[string]bool{}
	return o, nil
}

// on Windows the killed git.exe is a wrapper; the real git exits only once its unread output pipe breaks
func (o *objects) close() {
	_ = o.in.Close()
	_ = o.stdout.Close()
	o.cancel()
	_ = o.cmd.Wait()
}

func (o *objects) read(id string, keep int64) (typ string, data []byte, ok bool, err error) {
	if _, err := fmt.Fprintf(o.in, "%s\n", id); err != nil {
		return "", nil, false, o.fail(err)
	}
	header, err := o.out.ReadString('\n')
	if err != nil {
		return "", nil, false, o.fail(err)
	}

	fields := strings.Fields(header)
	if len(fields) == 2 && fields[1] == "missing" {
		return "", nil, false, fmt.Errorf("object %s is missing", id)
	}
	if len(fields) != 3 {
		return "", nil, false, fmt.Errorf("cat-file: bad header %q", header)
	}
	typ = fields[1]
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return "", nil, false, fmt.Errorf("cat-file: bad size %q", header)
	}
	if o.onRead != nil {
		o.onRead(id, typ)
	}

	copied, err := o.copyOut(id, fields[0])
	if err != nil {
		return "", nil, false, err
	}
	defer copied.discard()

	h := o.newHash()
	w := io.MultiWriter(h, copied)
	fmt.Fprintf(w, "%s %d\x00", typ, size)
	var buf *bytes.Buffer
	if size <= keep {
		buf = bytes.NewBuffer(make([]byte, 0, size))
		w = io.MultiWriter(w, buf)
	}
	if _, err := io.CopyN(w, o.out, size); err != nil {
		return "", nil, false, o.fail(err)
	}
	if _, err := o.out.Discard(1); err != nil {
		return "", nil, false, o.fail(err)
	}

	ok = fields[0] == id && hex.EncodeToString(h.Sum(nil)) == id
	if ok {
		if err := copied.save(); err != nil {
			return "", nil, false, err
		}
		if o.store != "" {
			o.stored[id] = true
		}
	}
	if buf != nil {
		data = buf.Bytes()
	}
	return typ, data, ok, nil
}

type storeCopy struct {
	tmp  *os.File
	zw   *zlib.Writer
	path string
	err  error
}

func (o *objects) copyOut(id, got string) (*storeCopy, error) {
	if o.store == "" || o.stored[id] || got != id || len(id) < 3 {
		return &storeCopy{}, nil
	}

	path := filepath.Join(o.store, id[:2], id[2:])
	if _, err := os.Lstat(path); err == nil {
		o.stored[id] = true
		return &storeCopy{}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("make verified store: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "tmp-*")
	if err != nil {
		return nil, fmt.Errorf("make verified object: %w", err)
	}
	return &storeCopy{tmp: tmp, zw: zlib.NewWriter(tmp), path: path}, nil
}

func (c *storeCopy) Write(p []byte) (int, error) {
	if c.zw != nil && c.err == nil {
		_, c.err = c.zw.Write(p)
	}
	return len(p), nil
}

func (c *storeCopy) save() error {
	if c.tmp == nil {
		return nil
	}

	err := c.err
	if cerr := c.zw.Close(); err == nil {
		err = cerr
	}
	if cerr := c.tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(c.tmp.Name(), c.path)
	}
	if err != nil {
		return fmt.Errorf("save verified object: %w", err)
	}
	c.tmp = nil
	return nil
}

func (c *storeCopy) discard() {
	if c.tmp == nil {
		return
	}
	_ = c.tmp.Close()
	_ = os.Remove(c.tmp.Name())
}

func (o *objects) fail(err error) error {
	return gitError("cat-file", err, o.stderr.String())
}

func (o *objects) mark(path, id string) {
	if o.bad[id] {
		return
	}
	o.bad[id] = true
	o.tampered = append(o.tampered, Tampered{Path: path, Object: id})
}

func (o *objects) commitTree(id string) (string, error) {
	typ, data, ok, err := o.read(id, 1<<20)
	if err != nil {
		return "", err
	}
	if !ok || typ != "commit" {
		o.mark("", id)
	}

	first, _, _ := strings.Cut(string(data), "\n")
	tree, found := strings.CutPrefix(first, "tree ")
	if !found {
		return "", fmt.Errorf("commit %s has no tree", id)
	}
	return tree, nil
}

func (o *objects) tree(id, path string) ([]treeEntry, bool, error) {
	if id == "" {
		return nil, true, nil
	}
	if entries, ok := o.trees[id]; ok {
		return entries, true, nil
	}
	if o.bad[id] {
		return nil, false, nil
	}

	typ, data, ok, err := o.read(id, 64<<20)
	if err != nil {
		return nil, false, err
	}
	if !ok || typ != "tree" {
		o.mark(path, id)
		return nil, false, nil
	}
	if data == nil {
		return nil, false, fmt.Errorf("tree %s is too large", id)
	}

	entries, err := parseTree(data, o.newHash().Size())
	if err != nil {
		return nil, false, err
	}
	o.trees[id] = entries
	return entries, true, nil
}

func (o *objects) keep(tree string) error {
	_, _, err := o.tree(tree, "")
	return err
}

func (o *objects) blob(id, path string) error {
	if _, done := o.blobs[id]; done || o.bad[id] {
		return nil
	}

	typ, _, ok, err := o.read(id, 0)
	if err != nil {
		return err
	}
	if !ok || typ != "blob" {
		o.mark(path, id)
		return nil
	}
	o.blobs[id] = true
	return nil
}

// walk verifies only the trees that differ: git skips a subtree whose id is equal on both sides
func (o *objects) walk(a, b, prefix string, blobs map[string]blobPair) error {
	if a == b {
		return nil
	}

	dir := strings.TrimSuffix(prefix, "/")
	left, okA, err := o.tree(a, dir)
	if err != nil {
		return err
	}
	right, okB, err := o.tree(b, dir)
	if err != nil {
		return err
	}
	if !okA || !okB {
		return nil
	}

	byName := map[string][2]*treeEntry{}
	var names []string
	for i := range left {
		names = append(names, left[i].name)
		byName[left[i].name] = [2]*treeEntry{&left[i], nil}
	}
	for i := range right {
		pair, seen := byName[right[i].name]
		if !seen {
			names = append(names, right[i].name)
		}
		pair[1] = &right[i]
		byName[right[i].name] = pair
	}

	for _, name := range names {
		pair := byName[name]
		x, y := pair[0], pair[1]
		if x != nil && y != nil && x.id == y.id && x.mode == y.mode {
			continue
		}

		if err := o.walk(subtree(x), subtree(y), prefix+name+"/", blobs); err != nil {
			return err
		}

		p := prefix + name
		bp := blobs[p]
		if x != nil && x.mode != modeTree {
			bp.oldMode = x.mode
		}
		if y != nil && y.mode != modeTree {
			bp.newMode = y.mode
		}
		if id := blobID(x); id != "" && blobID(y) == id {
			if err := o.blob(id, p); err != nil {
				return err
			}
		}
		if id := blobID(x); id != "" && (blobID(y) != id) {
			bp.old = id
			if err := o.blob(id, p); err != nil {
				return err
			}
		}
		if id := blobID(y); id != "" && (blobID(x) != id) {
			bp.new = id
			if err := o.blob(id, p); err != nil {
				return err
			}
		}
		if bp != (blobPair{}) {
			blobs[p] = bp
		}
	}
	return nil
}

func (o *objects) readBlob(tree, path string) ([]byte, error) {
	mode, id, ok, err := o.entry(tree, path)
	if err != nil {
		return nil, err
	}
	if !ok || mode == modeTree {
		return nil, fs.ErrNotExist
	}

	typ, data, ok, err := o.read(id, 1<<20)
	if err != nil {
		return nil, err
	}
	if !ok || typ != "blob" {
		o.mark(path, id)
		return nil, fmt.Errorf("%w: %s", ErrTampered, id)
	}
	if data == nil {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return data, nil
}

func (o *objects) entry(tree, path string) (mode, id string, ok bool, err error) {
	parts := strings.Split(path, "/")
	id, dir := tree, ""
	for i, name := range parts {
		entries, verified, err := o.tree(id, dir)
		if err != nil {
			return "", "", false, err
		}
		if !verified {
			return "", "", false, fmt.Errorf("%w: %s", ErrTampered, id)
		}

		var found *treeEntry
		for j := range entries {
			if entries[j].name == name {
				found = &entries[j]
				break
			}
		}
		if found == nil || (i < len(parts)-1 && found.mode != modeTree) {
			return "", "", false, nil
		}
		mode, id, dir = found.mode, found.id, strings.Join(parts[:i+1], "/")
	}
	return mode, id, true, nil
}

func (o *objects) recheck(oldID, newID string) (lineDiff, bool) {
	var sides [2][]byte
	left := o.recheckLeft
	for i, id := range []string{oldID, newID} {
		if id == "" {
			continue
		}
		typ, data, ok, err := o.read(id, left)
		if err != nil || !ok || typ != "blob" || data == nil || !textLike(data) {
			return lineDiff{}, false
		}
		sides[i] = data
		left -= int64(len(data))
	}
	o.recheckLeft = left
	return diffLines(sides[0], sides[1]), true
}

func subtree(e *treeEntry) string {
	if e == nil || e.mode != modeTree {
		return ""
	}
	return e.id
}

func blobID(e *treeEntry) string {
	if e == nil || e.mode == modeTree || e.mode == modeGitlink {
		return ""
	}
	return e.id
}

func parseTree(data []byte, idLen int) ([]treeEntry, error) {
	var entries []treeEntry
	for len(data) > 0 {
		sp := bytes.IndexByte(data, ' ')
		nul := bytes.IndexByte(data, 0)
		if sp < 0 || nul < sp || len(data) < nul+1+idLen {
			return nil, errors.New("parse tree: bad entry")
		}
		entries = append(entries, treeEntry{
			mode: string(data[:sp]),
			name: string(data[sp+1 : nul]),
			id:   hex.EncodeToString(data[nul+1 : nul+1+idLen]),
		})
		data = data[nul+1+idLen:]
	}
	return entries, nil
}
