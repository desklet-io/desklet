package changes

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
)

type WriteError struct {
	Err      error
	Restored bool
}

func (e *WriteError) Error() string { return e.Err.Error() }

func (e *WriteError) Unwrap() error { return e.Err }

// Obstacles are what the folder has on disk where the writes go but its tree does not hold, like ignored files
func Obstacles(repo string, writes []Change) []string {
	removed := map[string]bool{}
	for _, c := range writes {
		if c.Removed() {
			removed[c.Path] = true
		}
	}

	var in []string
	for _, c := range writes {
		if c.Removed() {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(c.Path))); err == nil && (fi.IsDir() || c.OldMode == "") {
			in = append(in, c.Path)
			continue
		}
		for dir := path.Dir(c.Path); dir != "."; dir = path.Dir(dir) {
			fi, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(dir)))
			if err != nil {
				continue
			}
			if !fi.IsDir() && !removed[dir] {
				in = append(in, c.Path)
				break
			}
		}
	}
	return in
}

func (p *Private) Write(ctx context.Context, list []Change) error {
	if err := p.write(ctx, list); err != nil {
		if rerr := p.Restore(ctx, list); rerr != nil {
			return &WriteError{Err: rerr}
		}
		return &WriteError{Err: err, Restored: true}
	}
	return nil
}

func (p *Private) write(ctx context.Context, list []Change) error {
	for _, c := range list {
		if c.Removed() {
			if err := removePath(p.g.dir, c.Path); err != nil {
				return err
			}
		}
	}
	return p.Checkout(ctx, list, false)
}

func (p *Private) Restore(ctx context.Context, list []Change) error {
	for _, c := range list {
		if c.OldMode != "" {
			continue
		}
		if err := removePath(p.g.dir, c.Path); err != nil {
			return err
		}
	}
	return p.Checkout(ctx, list, true)
}

// a parent that became a link out of the folder must not take the removal with it
func removePath(repo, rel string) error {
	root, err := os.OpenRoot(repo)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()

	name := filepath.FromSlash(rel)
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	for dir := filepath.Dir(name); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if root.Remove(dir) != nil {
			break
		}
	}
	return nil
}
