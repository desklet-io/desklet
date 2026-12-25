package hoststate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
)

func (d *Dir) protectedWorkPath() string {
	return filepath.Join(d.root, "protected-work.json")
}

func (d *Dir) MarkProtectedWork(path string) error {
	d.protectedWorkMu.Lock()
	defer d.protectedWorkMu.Unlock()

	var paths []string
	if err := readJSON(d.protectedWorkPath(), &paths); err != nil {
		return err
	}
	path = ResolvePath(path)
	if slices.Contains(paths, path) {
		return nil
	}

	paths = slices.DeleteFunc(paths, func(p string) bool {
		_, err := os.Stat(p)
		return errors.Is(err, os.ErrNotExist)
	})
	return writeJSON(d.protectedWorkPath(), append(paths, path))
}

func (d *Dir) ProtectedWorkIn(path string) (bool, error) {
	d.protectedWorkMu.Lock()
	defer d.protectedWorkMu.Unlock()

	var paths []string
	if err := readJSON(d.protectedWorkPath(), &paths); err != nil {
		return false, err
	}
	path = ResolvePath(path)
	return slices.ContainsFunc(paths, func(p string) bool { return within(p, path) }), nil
}
