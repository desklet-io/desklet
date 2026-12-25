package changes

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	storeFile       = "store.json"
	asideDir        = "desklet-removed"
	maxStoreEntries = 2_000_000
	cacheTimeout    = 60 * time.Second
	alternatesFile  = "info/alternates"
	commitGraph     = "commit-graph"
	multiPackIndex  = "multi-pack-index"
)

var packExts = []string{".pack", ".idx", ".rev", ".bitmap", ".keep", ".promisor", ".mtimes"}

type storeStamp struct {
	Dev   uint64 `json:"d,omitempty"`
	Ino   uint64 `json:"i,omitempty"`
	Size  int64  `json:"s"`
	Mtime int64  `json:"m"`
	Ctime int64  `json:"c,omitempty"`
}

type storeManifest struct {
	Format     string                `json:"format"`
	Loose      map[string]storeStamp `json:"loose"`
	Files      map[string]storeStamp `json:"files"`
	Alternates []byte                `json:"alternates"`
	Unchecked  bool                  `json:"unchecked,omitempty"`
}

type StoreReport struct {
	Forged     []string
	Lost       []string
	Packs      []string
	Caches     []string
	Links      []string
	Alternates bool
	Unchecked  bool
}

func (r StoreReport) Empty() bool {
	return len(r.Forged) == 0 && len(r.Lost) == 0 && len(r.Packs) == 0 && len(r.Caches) == 0 && len(r.Links) == 0 &&
		!r.Alternates &&
		!r.Unchecked
}

func (b *Base) snapshotStore(ctx context.Context) error {
	format, err := b.git().objectFormat(ctx)
	if err != nil {
		return err
	}

	m := storeManifest{Format: format}
	var full bool
	if m.Loose, m.Files, _, full, err = scanStore(b.Objects, maxStoreEntries); err != nil {
		return err
	}
	m.Unchecked = !full
	if m.Alternates, err = readAlternates(b.Objects); err != nil {
		return err
	}

	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode the object store manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(b.Private, storeFile), data, 0o600); err != nil {
		return fmt.Errorf("write the object store manifest: %w", err)
	}
	return nil
}

func (b *Base) CheckStore(ctx context.Context) (StoreReport, error) {
	var rep StoreReport
	data, err := os.ReadFile(filepath.Join(b.Private, storeFile))
	if errors.Is(err, fs.ErrNotExist) {
		return StoreReport{Unchecked: true}, nil
	}
	if err != nil {
		return rep, fmt.Errorf("read the object store manifest: %w", err)
	}
	var m storeManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return rep, fmt.Errorf("decode the object store manifest: %w", err)
	}

	if rep.Alternates, err = restoreAlternates(b.Objects, m.Alternates); err != nil {
		return rep, err
	}

	loose, files, linked, full, err := scanStore(b.Objects, maxStoreEntries)
	if err != nil {
		return rep, err
	}
	rep.Unchecked = m.Unchecked || !full

	g := b.git()
	g.objects = ""
	aside := filepath.Join(filepath.Dir(b.Objects), asideDir, time.Now().UTC().Format("20060102T150405.000000000Z"))
	for _, fan := range linked {
		if err := setAside(b.Objects, aside, fan); err != nil {
			return rep, err
		}
		rep.Links = append(rep.Links, fan)
	}
	if !rep.Unchecked {
		if err := b.checkLoose(ctx, g, m, loose, aside, &rep); err != nil {
			return rep, err
		}
	}
	if err := b.checkPacks(ctx, g, m.Files, files, aside, &rep); err != nil {
		return rep, err
	}
	if err := b.checkCaches(ctx, g, m.Files, files, &rep); err != nil {
		return rep, err
	}
	return rep, nil
}

func scanStore(objects string, limit int) (loose, files map[string]storeStamp, linked []string, full bool, err error) {
	root, err := os.OpenRoot(objects)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("read the object store: %w", err)
	}
	defer root.Close()

	loose, files = map[string]storeStamp{}, map[string]storeStamp{}
	n := 0
	for i := range 256 {
		fan := fmt.Sprintf("%02x", i)
		fi, err := root.Lstat(fan)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("read the object store: %w", err)
		}
		// a linked fan-out folder would make the check read and move files outside the store
		if !fi.IsDir() {
			linked = append(linked, fan)
			continue
		}

		names, err := readNames(root, fan)
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("read the object store: %w", err)
		}
		for _, name := range names {
			if !looseName(name) {
				continue
			}
			n++
			if n > limit {
				return loose, files, linked, false, nil
			}
			fi, err := root.Lstat(filepath.Join(fan, name))
			if err != nil {
				continue
			}
			loose[fan+"/"+name] = stampOf(fi)
		}
	}

	for _, dir := range []string{"pack", "info"} {
		err := filepath.WalkDir(filepath.Join(objects, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			n++
			if n > limit {
				return fs.SkipAll
			}
			fi, err := d.Info()
			if err != nil {
				return nil //nolint:nilerr // a file removed during the walk
			}
			rel, err := filepath.Rel(objects, p)
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = stampOf(fi)
			return nil
		})
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("read the object store: %w", err)
		}
	}
	return loose, files, linked, n <= limit, nil
}

func readNames(root *os.Root, dir string) ([]string, error) {
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

func looseName(name string) bool {
	if len(name) != 38 && len(name) != 62 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func stampOf(fi fs.FileInfo) storeStamp {
	dev, ino := fileID(fi)
	return storeStamp{Dev: dev, Ino: ino, Size: fi.Size(), Mtime: fi.ModTime().UnixNano(), Ctime: ctime(fi)}
}

func readAlternates(objects string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(objects, filepath.FromSlash(alternatesFile)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read alternates: %w", err)
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

func restoreAlternates(objects string, want []byte) (bool, error) {
	p := filepath.Join(objects, filepath.FromSlash(alternatesFile))
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if want == nil {
			return false, nil
		}
	case err != nil:
		return false, fmt.Errorf("read alternates: %w", err)
	case fi.Mode().IsRegular() && want != nil:
		now, err := os.ReadFile(p)
		if err != nil {
			return false, fmt.Errorf("read alternates: %w", err)
		}
		if bytes.Equal(now, want) {
			return false, nil
		}
	}

	if err := os.RemoveAll(p); err != nil {
		return false, fmt.Errorf("remove alternates: %w", err)
	}
	if want == nil {
		return true, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // git's own folder mode
		return false, fmt.Errorf("restore alternates: %w", err)
	}
	if err := os.WriteFile(p, want, 0o644); err != nil { //nolint:gosec // git's own file mode
		return false, fmt.Errorf("restore alternates: %w", err)
	}
	return true, nil
}

func (b *Base) checkLoose(ctx context.Context, g *gitCmd, m storeManifest, loose map[string]storeStamp, aside string,
	rep *StoreReport) error {
	newHash, err := hashFor(m.Format)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(b.Objects)
	if err != nil {
		return fmt.Errorf("read the object store: %w", err)
	}
	defer root.Close()

	var removed []string
	for name, st := range loose {
		if old, ok := m.Loose[name]; ok && old == st {
			continue
		}
		// a case-insensitive disk serves an upper-case name for the lower-case id git asks for
		id := strings.ToLower(strings.Replace(name, "/", "", 1))
		forged, err := looseForged(root, filepath.FromSlash(name), id, newHash)
		if err != nil {
			rep.Unchecked = true
			continue
		}
		if !forged {
			continue
		}
		if err := setAside(b.Objects, aside, name); err != nil {
			return err
		}
		removed = append(removed, id)
	}
	if len(removed) == 0 {
		return nil
	}

	slices.Sort(removed)
	out, err := g.run(ctx, []byte(strings.Join(removed, "\n")+"\n"), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(out)) {
		id, missing := strings.CutSuffix(strings.TrimSpace(line), " missing")
		if missing {
			rep.Lost = append(rep.Lost, id)
		} else {
			rep.Forged = append(rep.Forged, id)
		}
	}
	return nil
}

// a read error is no proof of a forgery, so it leaves the object where it is
func looseForged(root *os.Root, name, id string, newHash func() hash.Hash) (bool, error) {
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return true, nil
	}

	f, err := root.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()

	src := &readErrs{r: f}
	z, err := zlib.NewReader(src)
	if err != nil {
		return src.err == nil, src.err
	}
	r := bufio.NewReader(z)
	header, err := r.ReadString(0)
	if err != nil || len(header) > 32 {
		return src.err == nil, src.err
	}
	typ, size, ok := strings.Cut(strings.TrimSuffix(header, "\x00"), " ")
	n, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || !slices.Contains([]string{"blob", "tree", "commit", "tag"}, typ) {
		return true, nil
	}

	h := newHash()
	h.Write([]byte(header))
	got, err := io.Copy(h, r)
	if src.err != nil {
		return false, src.err
	}
	return err != nil || got != n || hex.EncodeToString(h.Sum(nil)) != id, nil
}

type readErrs struct {
	r   io.Reader
	err error
}

func (e *readErrs) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		e.err = err
	}
	return n, err
}

func (b *Base) checkPacks(ctx context.Context, g *gitCmd, before, now map[string]storeStamp, aside string,
	rep *StoreReport) error {
	changed := func(name string) bool {
		st, ok := now[name]
		return ok && before[name] != st
	}

	for name := range now {
		group, ok := strings.CutSuffix(name, ".idx")
		if !ok || !inPackDir(group) || !changed(name) && !changed(group+".pack") {
			continue
		}

		vctx, cancel := context.WithTimeout(ctx, gitTimeout)
		_, err := g.run(vctx, nil, "verify-pack", filepath.Join(b.Objects, filepath.FromSlash(name)))
		timedOut := vctx.Err() != nil
		cancel()
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// only git finishing its check with a failure proves anything: a timeout, a signal or no git at all do not
		if timedOut || !gitRejected(err) {
			rep.Unchecked = true
			continue
		}
		for _, ext := range packExts {
			if err := setAside(b.Objects, aside, group+ext); err != nil {
				return err
			}
		}
		rep.Packs = append(rep.Packs, path.Base(group))
	}

	for name := range now {
		if inPackDir(name) && (strings.HasSuffix(name, ".rev") || strings.HasSuffix(name, ".bitmap")) &&
			changed(name) {
			if err := removeStoreFile(b.Objects, name); err != nil {
				return err
			}
		}
	}
	slices.Sort(rep.Packs)
	return nil
}

// git loads every *.idx in objects/pack, whatever its name
func inPackDir(name string) bool {
	rest, ok := strings.CutPrefix(name, "pack/")
	return ok && rest != "" && !strings.Contains(rest, "/")
}

func (b *Base) checkCaches(ctx context.Context, g *gitCmd, before, now map[string]storeStamp, rep *StoreReport) error {
	caches := []struct {
		name    string
		changed func(string) bool
		verify  []string
		remove  []string
	}{
		{
			name: commitGraph,
			changed: func(n string) bool {
				return n == "info/commit-graph" || strings.HasPrefix(n, "info/commit-graphs/")
			},
			verify: []string{"commit-graph", "verify"},
			remove: []string{"info/commit-graph", "info/commit-graphs"},
		},
		{
			name:    multiPackIndex,
			changed: func(n string) bool { return strings.HasPrefix(n, "pack/multi-pack-index") },
			verify:  []string{"multi-pack-index", "verify"},
		},
	}

	for _, c := range caches {
		touched := false
		for name, st := range now {
			if c.changed(name) && before[name] != st {
				touched = true
				break
			}
		}
		if !touched {
			continue
		}

		vctx, cancel := context.WithTimeout(ctx, cacheTimeout)
		_, err := g.run(vctx, nil, c.verify...)
		timedOut := vctx.Err() != nil
		cancel()
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if timedOut || !gitRejected(err) {
			rep.Unchecked = true
			continue
		}

		remove := c.remove
		for name := range now {
			if c.changed(name) && c.remove == nil {
				remove = append(remove, name)
			}
		}
		for _, name := range remove {
			if err := removeStoreFile(b.Objects, name); err != nil {
				return err
			}
		}
		rep.Caches = append(rep.Caches, c.name)
	}
	return nil
}

func gitRejected(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() > 0
}

// a pack or object that fails its check may still be the person's only copy, so it is moved, never deleted
func setAside(objects, aside, name string) error {
	root, err := os.OpenRoot(filepath.Dir(objects))
	if err != nil {
		return fmt.Errorf("set aside %s: %w", name, err)
	}
	defer root.Close()

	dst, err := filepath.Rel(root.Name(), filepath.Join(aside, filepath.FromSlash(name)))
	if err != nil {
		return fmt.Errorf("set aside %s: %w", name, err)
	}
	if err := root.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("set aside %s: %w", name, err)
	}
	src := filepath.Join(filepath.Base(objects), filepath.FromSlash(name))
	if err := root.Rename(src, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("set aside %s: %w", name, err)
	}
	return nil
}

func removeStoreFile(objects, name string) error {
	if err := os.RemoveAll(filepath.Join(objects, filepath.FromSlash(name))); err != nil {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return nil
}
