package runtimes

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (s Spec) OwnedFiles() []string {
	if s.Home.Owned == nil {
		return nil
	}
	var names []string
	for name := range s.Home.Owned("", "", Prefs{}) {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (s Spec) PrepareHome(home, modelURL, network string, p Prefs) error {
	if s.Home.Owned == nil {
		return fmt.Errorf("%s has no settings for protected runs", s.Name)
	}
	for name, data := range s.Home.Owned(modelURL, network, p) {
		if err := writeOwned(home, name, data); err != nil {
			return fmt.Errorf("prepare the %s home: %w", s.Name, err)
		}
	}
	return nil
}

func writeOwned(home, name string, data []byte) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()

	dir := "."
	for _, part := range strings.Split(filepath.Dir(name), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		dir = filepath.Join(dir, part)
		if err := realDir(root, dir); err != nil {
			return err
		}
	}

	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}

	tmp := fmt.Sprintf("%s.%s.tmp", name, rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp) //nolint:errcheck // gone after a successful rename

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func realDir(root *os.Root, dir string) error {
	info, err := root.Lstat(dir)
	if err == nil && info.IsDir() {
		return nil
	}
	if err == nil {
		if err := root.Remove(dir); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return root.Mkdir(dir, 0o700)
}
