package changes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxKeptText  = 1 << 20
	maxKeptTotal = 256 << 20
	maxHashFile  = 64 << 20
	maxHashTotal = 1 << 30
	maxEntries   = 20000
	manifestFile = "manifest.json"
)

var (
	countedNames = []string{"node_modules", "__pycache__", ".venv"}
	ignoredNames = append(slices.Clone(silentNames), countedNames...)
)

type Entry struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	Ctime int64  `json:"ctime,omitempty"`
	Mode  uint32 `json:"mode"`
	Sum   string `json:"sum,omitempty"`
	Text  bool   `json:"text,omitempty"`
}

type FolderBase struct {
	Dir          string   `json:"dir"`
	Private      string   `json:"private"`
	Ignore       []string `json:"ignore,omitempty"`
	MaxEntries   int      `json:"maxEntries,omitempty"`
	MaxHashBytes int64    `json:"maxHashBytes,omitempty"`
	Started      int64    `json:"started,omitempty"`
}

func StartFolder(ctx context.Context, opts Opts) (*FolderBase, error) {
	b := &FolderBase{Dir: opts.Dir, Private: opts.Private, Ignore: opts.Ignore, MaxEntries: opts.MaxEntries,
		MaxHashBytes: opts.MaxHashBytes, Started: time.Now().Add(-startSlack).UnixNano()}
	if err := os.MkdirAll(b.Private, 0o700); err != nil {
		return nil, fmt.Errorf("make snapshot dir: %w", err)
	}

	paths, err := b.walk(ctx, nil)
	if err != nil {
		return nil, err
	}
	entries, err := snapshotPaths(ctx, b.Dir, b.Private, paths, b.MaxHashBytes)
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(entries)
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(b.Private, manifestFile), data, 0o600); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	return b, nil
}

func (b *FolderBase) End(ctx context.Context) (*Set, error) {
	start, err := b.manifest()
	if err != nil {
		return nil, err
	}

	var counted []string
	paths, err := b.walk(ctx, func(rel string) { counted = append(counted, rel) })
	if err != nil {
		return nil, err
	}
	files, diffs, modes, state, err := compareEntries(ctx, b.Dir, b.Private, start, paths, b.MaxHashBytes)
	if err != nil {
		return nil, err
	}

	files, skipped := cleanPaths(files)
	set := &Set{State: state, Files: files, Skipped: skipped, extra: files, modes: modes, diffs: diffs}
	if b.Started != 0 {
		if err := countUncompared(b.Dir, counted, b.Started, nil, set); err != nil {
			return nil, err
		}
	}
	return set, nil
}

func (b *FolderBase) ReadBase(path string) ([]byte, error) {
	start, err := b.manifest()
	if err != nil {
		return nil, err
	}
	for _, e := range start {
		if e.Path != path {
			continue
		}
		if data, ok := keptText(b.Private, e); ok {
			return data, nil
		}
	}
	return nil, fs.ErrNotExist
}

func (b *FolderBase) manifest() ([]Entry, error) {
	data, err := os.ReadFile(filepath.Join(b.Private, manifestFile))
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	var start []Entry
	if err := json.Unmarshal(data, &start); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	return start, nil
}

func (b *FolderBase) walk(ctx context.Context, skipped func(rel string)) ([]string, error) {
	limit := b.MaxEntries
	if limit <= 0 {
		limit = maxEntries
	}

	var paths []string
	err := walkFolder(ctx, b.Dir, b.Ignore, func(rel string, _ fs.DirEntry) error {
		paths = append(paths, rel)
		if len(paths) > limit {
			return ErrTooLarge
		}
		return nil
	}, skipped)
	return paths, err
}

func walkFolder(ctx context.Context, dir string, ignore []string, visit func(rel string, d fs.DirEntry) error,
	skipped func(rel string)) error {
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if full == dir {
			return nil
		}

		if slices.Contains(ignoredNames, d.Name()) || slices.Contains(ignore, d.Name()) {
			if !d.IsDir() {
				return nil
			}
			if skipped != nil && slices.Contains(countedNames, d.Name()) {
				rel, err := filepath.Rel(dir, full)
				if err != nil {
					return err
				}
				skipped(filepath.ToSlash(rel))
			}
			return filepath.SkipDir
		}
		if d.IsDir() || (!d.Type().IsRegular() && d.Type()&fs.ModeSymlink == 0) {
			return nil
		}

		rel, err := filepath.Rel(dir, full)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(rel), d)
	})
	if err != nil {
		return fmt.Errorf("walk %s: %w", dir, err)
	}
	return nil
}

type snapshotter struct {
	root         *os.Root
	private      string
	hashed, kept int64
	maxHash      int64
}

func snapshotPaths(ctx context.Context, dir, private string, paths []string, maxHash int64) ([]Entry, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()
	s := &snapshotter{root: root, private: private, maxHash: maxHash}

	var entries []Entry
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e, ok, err := s.stat(p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}

		if _, err := s.hash(&e, true); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func (s *snapshotter) stat(p string) (e Entry, ok bool, err error) {
	fi, err := s.root.Lstat(filepath.FromSlash(p))
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("stat %s: %w", p, err)
	}
	if !fi.Mode().IsRegular() && fi.Mode()&fs.ModeSymlink == 0 {
		return Entry{}, false, nil
	}
	return Entry{Path: p, Size: fi.Size(), Mtime: fi.ModTime().UnixNano(), Ctime: ctime(fi), Mode: uint32(fi.Mode())},
		true, nil
}

func (s *snapshotter) hash(e *Entry, keep bool) ([]byte, error) {
	limit := s.maxHash
	if limit <= 0 {
		limit = maxHashTotal
	}
	if e.Size > maxHashFile || s.hashed+e.Size > limit {
		return nil, nil
	}
	s.hashed += e.Size

	sum, data, err := readContent(s.root, filepath.FromSlash(e.Path), fs.FileMode(e.Mode), e.Size)
	if err != nil {
		return nil, fmt.Errorf("hash %s: %w", e.Path, err)
	}
	e.Sum = sum

	if keep && data != nil && textLike(data) && s.kept+e.Size <= maxKeptTotal {
		if err := s.keepText(sum, data); err != nil {
			return nil, err
		}
		e.Text = true
		s.kept += e.Size
	}
	return data, nil
}

func (s *snapshotter) keepText(sum string, data []byte) error {
	dir := filepath.Join(s.private, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make kept files dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, sum), data, 0o600); err != nil {
		return fmt.Errorf("keep file: %w", err)
	}
	return nil
}

// the root keeps a symlink swapped in after the stat from reading outside the folder
func readContent(root *os.Root, name string, mode fs.FileMode, size int64) (sum string, small []byte, err error) {
	if mode&fs.ModeSymlink != 0 {
		target, err := root.Readlink(name)
		if err != nil {
			return "", nil, fmt.Errorf("read link: %w", err)
		}
		h := sha256.Sum256([]byte(target))
		return hex.EncodeToString(h[:]), []byte(target), nil
	}

	// a FIFO swapped in after the stat must not block the open
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, fmt.Errorf("open %s: %w", name, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", nil, fmt.Errorf("open %s: not a regular file", name)
	}

	h := sha256.New()
	var buf *bytes.Buffer
	w := io.Writer(h)
	if size <= maxKeptText {
		buf = bytes.NewBuffer(make([]byte, 0, size))
		w = io.MultiWriter(h, buf)
	}
	if _, err := io.Copy(w, io.LimitReader(f, size)); err != nil {
		return "", nil, fmt.Errorf("read %s: %w", name, err)
	}

	sum = hex.EncodeToString(h.Sum(nil))
	if buf == nil || buf.Len() > maxKeptText {
		return sum, nil, nil
	}
	return sum, buf.Bytes(), nil
}

func textLike(data []byte) bool {
	return utf8.Valid(data) && bytes.Count(data, []byte{0}) <= len(data)/100
}

func compareEntries(ctx context.Context, dir, private string, start []Entry, endPaths []string, maxHash int64) (
	files []File, diffs map[string]lineDiff, modes map[string]modePair, state string, err error) {
	before := map[string]Entry{}
	paths := slices.Clone(endPaths)
	for _, e := range start {
		before[e.Path] = e
		paths = append(paths, e.Path)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()
	s := &snapshotter{root: root, maxHash: maxHash}
	diffs, modes = map[string]lineDiff{}, map[string]modePair{}
	ends := sha256.New()
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, "", err
		}
		old, had := before[p]
		cur, ok, err := s.stat(p)
		if err != nil {
			return nil, nil, nil, "", err
		}
		if (!had && !ok) || (had && ok && sameStat(old, cur)) {
			continue
		}

		var data []byte
		if ok {
			if data, err = s.hash(&cur, false); err != nil {
				return nil, nil, nil, "", err
			}
		}

		sameContent := had && ok && old.Sum != "" && old.Sum == cur.Sum
		if sameContent && gitMode(old.Mode) == gitMode(cur.Mode) {
			continue
		}
		writeEnd(ends, p, cur, ok)

		var oldText, newText []byte
		var oldOK, newOK bool
		f := File{Path: p}
		switch {
		case !ok:
			f.Status = StatusDeleted
			oldText, oldOK = keptText(private, old)
			newOK = true
			modes[p] = modePair{old: gitMode(old.Mode)}
		case !had:
			f.Status = StatusAdded
			f.Mode = gitMode(cur.Mode)
			newText, newOK = data, data != nil && textLike(data)
			oldOK = true
			modes[p] = modePair{new: gitMode(cur.Mode)}
		default:
			f.Status = StatusModified
			f.Mode = gitMode(cur.Mode)
			modes[p] = modePair{old: gitMode(old.Mode), new: gitMode(cur.Mode)}
			if sameContent {
				files = append(files, f)
				continue
			}
			oldText, oldOK = keptText(private, old)
			newText, newOK = data, data != nil && textLike(data)
		}

		if !oldOK || !newOK {
			f.Binary = true
			files = append(files, f)
			continue
		}
		d := diffLines(oldText, newText)
		f.Added, f.Removed = d.added, d.removed
		diffs[p] = d
		files = append(files, f)
	}
	return files, diffs, modes, hex.EncodeToString(ends.Sum(nil)), nil
}

// the content sum names a hashed file, so a touch without a content change keeps the state
func writeEnd(w io.Writer, p string, cur Entry, ok bool) {
	switch {
	case !ok:
		_, _ = fmt.Fprintf(w, "%s\x00deleted\n", p)
	case cur.Sum != "":
		_, _ = fmt.Fprintf(w, "%s\x00%d\x00%s\n", p, cur.Mode, cur.Sum)
	default:
		_, _ = fmt.Fprintf(w, "%s\x00%d\x00%d\x00%d\x00%d\n", p, cur.Mode, cur.Size, cur.Mtime, cur.Ctime)
	}
}

func gitMode(m uint32) string {
	switch mode := fs.FileMode(m); {
	case mode&fs.ModeSymlink != 0:
		return "120000"
	case mode&0o111 != 0:
		return "100755"
	default:
		return "100644"
	}
}

// mtime can be set back, ctime cannot
func sameStat(old, cur Entry) bool {
	return old.Mode == cur.Mode && old.Size == cur.Size && old.Mtime == cur.Mtime && old.Ctime == cur.Ctime
}

func keptText(private string, e Entry) ([]byte, bool) {
	if !e.Text {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(private, "files", e.Sum))
	if err != nil {
		return nil, false
	}
	return data, true
}
