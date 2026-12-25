package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// git reads a commondir of "." as the folder's own .git, the same as no commondir
var placeholders = map[string][]byte{
	"commondir":       []byte(".\n"),
	"config.worktree": []byte("# read-only while a desklet run works in this folder\n"),
}

type GitWatch struct {
	Folder  string            `json:"folder"`
	GitDir  string            `json:"gitDir"`
	Missing []string          `json:"missing,omitempty"`
	Links   map[string]string `json:"links,omitempty"`
}

type RedirectCheck struct {
	w GitWatch
}

func NewRedirectCheck(p Policy) (*RedirectCheck, error) {
	candidates := []string{filepath.Join(p.GitDir, "commondir"), filepath.Join(p.GitDir, "config.worktree")}
	if p.Worktree != "" {
		own := filepath.Join(p.GitDir, "worktrees", filepath.Base(p.Worktree))
		candidates = append(candidates, filepath.Join(own, "commondir"), filepath.Join(own, "gitdir"),
			filepath.Join(own, "config.worktree"))
	}
	for _, path := range placeholderPaths(p) {
		candidates = appendUnique(candidates, path)
	}
	// bwrap cannot bind a path that does not exist yet, so a planted one is removed after the run
	candidates = appendUnique(candidates, filepath.Join(p.GitDir, "shallow"), filepath.Join(p.GitDir, "info"))
	candidates = appendUnique(candidates, p.Configs...)
	if _, err := os.Lstat(p.GitDir); errors.Is(err, fs.ErrNotExist) {
		candidates = []string{p.GitDir}
	}
	candidates = appendUnique(candidates, rootHeads(p)...)

	w := GitWatch{Folder: p.Folder, GitDir: p.GitDir}
	for _, path := range candidates {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) || isPlaceholder(path) {
			w.Missing = append(w.Missing, path)
		}
	}
	// a link the baseline misses would be taken for a planted one and removed
	links, unread, err := gitLinks(p.GitDir)
	if err == nil && len(unread) > 0 {
		err = fmt.Errorf("list the links in %s: cannot read %s", p.GitDir, strings.Join(unread, ", "))
	}
	if err != nil {
		return nil, err
	}
	w.Links = links
	return &RedirectCheck{w: w}, nil
}

func RestoreRedirectCheck(w GitWatch) *RedirectCheck {
	return &RedirectCheck{w: w}
}

func (c *RedirectCheck) Watch() GitWatch {
	return c.w
}

// Check leaves the placeholders: removing one while the run lives would unmount it in the sandbox
func (c *RedirectCheck) Check() (removed, kept []string, err error) {
	links, unread, err := gitLinks(c.w.GitDir)
	errs := []error{err}
	for _, path := range unread {
		kept = append(kept, c.name(path))
	}
	for _, path := range slices.Sorted(maps.Keys(links)) {
		if _, own := c.w.Links[path]; own {
			continue
		}
		if err := c.removeLink(path); err != nil {
			errs = append(errs, fmt.Errorf("remove the planted link %s: %w", path, err))
			kept = append(kept, c.name(path))
			continue
		}
		removed = append(removed, c.name(path))
	}

	// a mount over a link's target leaves the link itself writable, so a run can point it elsewhere, delete or replace it
	for _, path := range slices.Sorted(maps.Keys(c.w.Links)) {
		if target, err := os.Readlink(path); err == nil && target == c.w.Links[path] {
			continue
		}

		if err := c.restoreLink(path, c.w.Links[path]); err != nil {
			errs = append(errs, fmt.Errorf("restore the link %s: %w", path, err))
			kept = append(kept, c.name(path))
			continue
		}
		removed = append(removed, c.name(path))
	}

	for _, path := range c.w.Missing {
		if _, err := os.Lstat(path); err != nil || isPlaceholder(path) {
			continue
		}

		if err := c.remove(path); err != nil {
			errs = append(errs, fmt.Errorf("remove the planted %s: %w", path, err))
			kept = append(kept, c.name(path))
			continue
		}
		removed = append(removed, c.name(path))
	}
	return removed, kept, errors.Join(errs...)
}

func (c *RedirectCheck) RemovePlaceholders() error {
	var errs []error
	for _, path := range c.w.Missing {
		if !isPlaceholder(path) {
			continue
		}
		if err := c.remove(path); err != nil {
			errs = append(errs, fmt.Errorf("remove the placeholder %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// bwrap binds only paths that exist, so a run gets read-only placeholders for the redirect files it could create
func placeholderPaths(p Policy) []string {
	if info, err := os.Stat(p.GitDir); err != nil || !info.IsDir() {
		return nil
	}

	if p.Worktree != "" {
		own := filepath.Join(p.GitDir, "worktrees", filepath.Base(p.Worktree))
		if info, err := os.Lstat(own); err != nil || !info.IsDir() {
			return nil
		}
		return []string{filepath.Join(own, "config.worktree")}
	}

	paths := []string{filepath.Join(p.GitDir, "commondir"), filepath.Join(p.GitDir, "config.worktree")}
	worktrees := filepath.Join(p.GitDir, "worktrees")
	for _, d := range p.GitMetaDirs {
		if samePath(filepath.Dir(d), worktrees) {
			paths = append(paths, filepath.Join(d, "config.worktree"))
		}
	}
	return paths
}

func makePlaceholders(paths []string) error {
	for _, path := range paths {
		content := placeholders[filepath.Base(path)]
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o444) //nolint:gosec // a file inside the person's own folder
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("bwrap: create the placeholder %s: %w", path, err)
		}
		_, err = f.Write(content)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("bwrap: write the placeholder %s: %w", path, err)
		}
	}
	return nil
}

func isPlaceholder(path string) bool {
	want, ok := placeholders[filepath.Base(path)]
	if !ok {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(want)) {
		return false
	}
	got, err := os.ReadFile(path)
	return err == nil && bytes.Equal(got, want)
}

func (c *RedirectCheck) name(path string) string {
	name, err := filepath.Rel(c.w.Folder, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(name)
}

// git follows links under .git: gc and worktree prune delete what they point to, reflogs append to it
func gitLinks(gitDir string) (links map[string]string, unread []string, err error) {
	if info, err := os.Lstat(gitDir); err != nil || !info.IsDir() {
		return nil, nil, nil
	}

	links = map[string]string{}
	if err := walkLinks(gitDir, links, &unread); err != nil {
		return links, unread, fmt.Errorf("list the links in %s: %w", gitDir, err)
	}
	return links, unread, nil
}

// a folder the run made unreadable is opened up and listed once more, so it cannot hide a planted link
func walkLinks(root string, links map[string]string, unread *[]string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if d == nil || !d.IsDir() || !errors.Is(err, fs.ErrPermission) {
				return err
			}
			if path == root {
				*unread = append(*unread, path)
				return filepath.SkipDir
			}

			addOwnerAccess(root, path)
			if err := walkLinks(path, links, unread); err != nil {
				return err
			}
			return filepath.SkipDir
		}

		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("read the link %s: %w", path, err)
			}
			links[path] = target
			return nil
		}
		if d.IsDir() && d.Name() == "objects" && isGitDir(filepath.Dir(path)) {
			return filepath.SkipDir
		}
		return nil
	})
}

func isGitDir(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, "HEAD"))
	return err == nil
}

func (c *RedirectCheck) removeLink(path string) error {
	if err := os.Remove(path); err == nil {
		return nil
	}

	for d := filepath.Dir(path); inside(c.w.Folder, d); d = filepath.Dir(d) {
		addOwnerAccess(c.w.Folder, d)
	}
	return os.Remove(path)
}

func (c *RedirectCheck) restoreLink(path, target string) error {
	if err := c.remove(path); err != nil {
		return err
	}
	return os.Symlink(target, path)
}

func (c *RedirectCheck) remove(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}

	// the run may have made the folders read-only to keep its files
	for d := filepath.Dir(path); inside(c.w.Folder, d); d = filepath.Dir(d) {
		addOwnerAccess(c.w.Folder, d)
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			addOwnerAccess(c.w.Folder, p)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// through os.Root, so a folder the run swaps for a link between the check and the chmod cannot point it outside root
func addOwnerAccess(root, dir string) {
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer r.Close()

	if info, err := r.Lstat(rel); err == nil && info.IsDir() {
		_ = r.Chmod(rel, info.Mode().Perm()|0o700)
	}
}
