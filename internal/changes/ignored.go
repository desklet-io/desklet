package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const maxIgnored = 20000

var ignoredDirs = []string{".claude", ".codex", ".gemini", ".cursor", ".vscode", ".zed", ".idea", ".husky", ".githooks",
	".github", ".gitlab", ".circleci", ".buildkite", ".devcontainer", ".mvn", ".cargo", ".desklet"}

const (
	trackedDirsFile = "tracked-dirs"
	ignoredDirsFile = "ignored-dirs"
)

var (
	maxNewIgnored      = 2000
	maxNewIgnoredBytes = int64(64 << 20)
	maxUncompared      = 1_000_000
	maxUncomparedTime  = 30 * time.Second
)

var silentNames = []string{".git", ".desklet", ".DS_Store", "Thumbs.db", "desktop.ini", ".Trash"}

type ignoredFilter struct {
	sensitive func(string) bool
	beside    map[string]bool
	known     map[string]bool
	files     int
	bytes     int64
}

func (f *ignoredFilter) keep(p string) bool {
	return f.isSensitive(p) || f.beside[path.Dir(p)]
}

func (f *ignoredFilter) isSensitive(p string) bool {
	return f.sensitive != nil && f.sensitive(p)
}

func (f *ignoredFilter) isNew(dir string) bool {
	if f.known == nil {
		return false
	}
	for d := dir; d != "."; d = path.Dir(d) {
		if f.known[d] {
			return false
		}
	}
	return true
}

func (f *ignoredFilter) count(size int64) error {
	f.files++
	f.bytes += size
	if f.files > maxNewIgnored || f.bytes > maxNewIgnoredBytes {
		return ErrTooLarge
	}
	return nil
}

func (b *Base) snapshotIgnored(ctx context.Context, g *gitCmd) ([]Entry, error) {
	f := &ignoredFilter{sensitive: b.Sensitive}
	if b.InPlace {
		tracked, err := g.run(ctx, nil, "ls-files", "-z")
		if err != nil {
			return nil, err
		}
		f.beside = withParents(nil, splitZ(tracked))
		if err := writeList(filepath.Join(b.Private, trackedDirsFile), f.beside); err != nil {
			return nil, err
		}
	} else if b.Sensitive == nil {
		return nil, nil
	}

	paths, dirs, err := g.ignored(ctx, f)
	if err != nil {
		return nil, err
	}
	if b.InPlace {
		if err := writeList(filepath.Join(b.Private, ignoredDirsFile), setOf(dirs)); err != nil {
			return nil, err
		}
	}
	return snapshotPaths(ctx, b.Dir, b.Private, paths, 0)
}

func (b *Base) compareIgnored(ctx context.Context, g *gitCmd, files []File, set *Set) ([]File, error) {
	f := &ignoredFilter{sensitive: b.Sensitive}
	if b.InPlace {
		var err error
		if f.beside, err = readList(filepath.Join(b.Private, trackedDirsFile)); err != nil {
			return nil, err
		}
		if f.known, err = readList(filepath.Join(b.Private, ignoredDirsFile)); err != nil {
			return nil, err
		}
		// a new folder's own .gitignore can hide files beside the ones the review lists
		for _, fl := range files {
			f.beside = withParents(f.beside, []string{fl.Path})
		}
	} else if b.Sensitive == nil {
		return files, nil
	}

	paths, _, err := g.ignored(ctx, f)
	if err != nil {
		return nil, err
	}
	changed, changedDiffs, modes, state, err := compareEntries(ctx, b.Dir, b.Private, b.Ignored, paths, 0)
	if err != nil {
		return nil, err
	}
	set.State += " " + state
	if len(changed) == 0 {
		return files, nil
	}

	listed := map[string]bool{}
	for _, fl := range files {
		listed[fl.Path] = true
	}
	for _, c := range changed {
		if listed[c.Path] {
			continue
		}
		files = append(files, c)
		set.extra = append(set.extra, c)
		set.modes[c.Path] = modes[c.Path]
		if d, ok := changedDiffs[c.Path]; ok {
			set.diffs[c.Path] = d
		}
		if !f.isSensitive(c.Path) {
			set.IgnoredShown = append(set.IgnoredShown, c.Path)
		}
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

func (b *Base) countIgnored(files []File, set *Set) error {
	if !b.InPlace {
		return nil
	}
	dirs, err := readList(filepath.Join(b.Private, ignoredDirsFile))
	if err != nil {
		return err
	}

	listed := map[string]bool{}
	for _, f := range files {
		listed[f.Path] = true
	}
	return countUncompared(b.Dir, slices.Sorted(maps.Keys(dirs)), b.Started, listed, set)
}

func countUncompared(dir string, dirs []string, since int64, listed map[string]bool, set *Set) error {
	if len(dirs) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()

	counted := map[string]bool{}
	for _, d := range dirs {
		if slices.Contains(silentNames, path.Base(d)) || under(counted, d) {
			continue
		}
		counted[d] = true
		n, err := countSince(root, d, since, maxUncompared, listed)
		if errors.Is(err, ErrTooLarge) {
			set.UncomparedTooMany = true
			return nil
		}
		if err != nil {
			return err
		}
		if n > 0 {
			if set.Uncompared == nil {
				set.Uncompared = map[string]int{}
			}
			set.Uncompared[d] = n
		}
	}
	return nil
}

func under(dirs map[string]bool, d string) bool {
	for p := path.Dir(d); p != "."; p = path.Dir(p) {
		if dirs[p] {
			return true
		}
	}
	return false
}

func countSince(root *os.Root, dir string, since int64, limit int, listed map[string]bool) (n int, err error) {
	fi, err := root.Lstat(filepath.FromSlash(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		if changedSince(fi, since) {
			return 1, nil
		}
		return 0, nil
	}

	deadline := time.Now().Add(maxUncomparedTime)
	seen := 0
	err = fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return skipEntry(d)
		}
		if err != nil {
			return err
		}
		seen++
		if seen > limit || time.Now().After(deadline) {
			return ErrTooLarge
		}
		if !d.Type().IsRegular() && d.Type()&fs.ModeSymlink == 0 || listed[p] {
			return nil
		}

		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if changedSince(fi, since) {
			n++
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("count %s: %w", dir, err)
	}
	return n, nil
}

func skipEntry(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return fs.SkipDir
	}
	return nil
}

func changedSince(fi fs.FileInfo, since int64) bool {
	t := ctime(fi)
	if t == 0 {
		t = fi.ModTime().UnixNano()
	}
	return t >= since
}

func (g *gitCmd) ignored(ctx context.Context, f *ignoredFilter) (paths, dirs []string, err error) {
	out, err := g.run(ctx, nil, "ls-files", "-o", "-i", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, nil, err
	}

	all := func(string) bool { return true }
	for _, p := range splitZ(out) {
		dir, collapsed := strings.CutSuffix(p, "/")
		switch {
		case !collapsed:
			if f.keep(p) {
				paths = append(paths, p)
			}
		case f.isNew(dir):
			if paths, err = walkIgnored(g.dir, dir, all, f.count, paths); err != nil {
				return nil, nil, err
			}
		case slices.ContainsFunc(ignoredDirs, func(d string) bool { return strings.EqualFold(d, path.Base(dir)) }):
			if paths, err = walkIgnored(g.dir, dir, f.keep, nil, paths); err != nil {
				return nil, nil, err
			}
		}
		if collapsed {
			dirs = append(dirs, dir)
		}
		if len(paths) > maxIgnored {
			return nil, nil, ErrTooLarge
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), dirs, nil
}

func walkIgnored(root, dir string, keep func(string) bool, count func(int64) error, paths []string) ([]string, error) {
	err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(full string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrPermission) {
			return skipEntry(d)
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		p := filepath.ToSlash(rel)
		if !keep(p) {
			return nil
		}

		if count != nil {
			info, err := d.Info()
			if err != nil {
				return err
			}
			if err := count(info.Size()); err != nil {
				return err
			}
		}
		paths = append(paths, p)
		if len(paths) > maxIgnored {
			return ErrTooLarge
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	return paths, nil
}

func withParents(dirs map[string]bool, paths []string) map[string]bool {
	if dirs == nil {
		dirs = map[string]bool{}
	}
	for _, p := range paths {
		for d := path.Dir(p); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			if d == "." {
				break
			}
		}
	}
	return dirs
}

func setOf(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, s := range list {
		set[s] = true
	}
	return set
}

func writeList(name string, set map[string]bool) error {
	var buf bytes.Buffer
	for _, s := range slices.Sorted(maps.Keys(set)) {
		buf.WriteString(s)
		buf.WriteByte(0)
	}
	if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(name), err)
	}
	return nil
}

func readList(name string) (map[string]bool, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(name), err)
	}
	return setOf(splitZ(data)), nil
}
