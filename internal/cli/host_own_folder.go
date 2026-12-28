package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	ownFolderName = "Desklet"
	finderFile    = ".DS_Store"
)

func (c Common) addOwnFolder(dir *hoststate.Dir) (*hoststate.Folder, error) {
	cfg, err := dir.LoadConfig()
	if err != nil || hasOwnFolder(cfg) {
		return nil, err
	}

	rules := c.folderRules(dir)
	if !filepath.IsAbs(rules.Home) {
		return nil, errors.New("the home folder is unknown")
	}

	var added *hoststate.Folder
	_, err = dir.UpdateConfig(c.Ctx, func(cfg *hoststate.Config) error {
		if hasOwnFolder(*cfg) {
			return nil
		}

		f, err := ownFolder(c.Ctx, rules, *cfg)
		if err != nil {
			return err
		}
		cfg.Folders = append(cfg.Folders, f)
		added = &f
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

func hasOwnFolder(cfg hoststate.Config) bool {
	return slices.ContainsFunc(cfg.Folders, func(f hoststate.Folder) bool { return f.Own })
}

func ownFolder(ctx context.Context, rules folders.Rules, cfg hoststate.Config) (hoststate.Folder, error) {
	path := filepath.Join(rules.Home, ownFolderName)
	made, err := emptyFolder(path)
	if err != nil {
		return hoststate.Folder{}, err
	}

	f, err := checkOwnFolder(ctx, rules, cfg, path)
	if err != nil && made {
		_ = os.Remove(path)
	}
	return f, err
}

func emptyFolder(path string) (made bool, err error) {
	err = os.Mkdir(path, 0o700)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return false, err
	}

	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a folder", displayPath(path))
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() != finderFile }) {
		return false, fmt.Errorf("%s is not empty", displayPath(path))
	}
	return false, nil
}

func checkOwnFolder(ctx context.Context, rules folders.Rules, cfg hoststate.Config, path string) (hoststate.Folder,
	error) {
	resolved, err := rules.Check(path, listedFolders(cfg))
	if err != nil {
		return hoststate.Folder{}, err
	}
	if !validText(resolved) || len(resolved) > maxPathBytes {
		return hoststate.Folder{}, fmt.Errorf("the path of %s must be valid text of at most %d bytes", path, maxPathBytes)
	}

	git, err := folders.Detect(ctx, resolved)
	if err != nil {
		return hoststate.Folder{}, err
	}
	if git.Git {
		return hoststate.Folder{}, fmt.Errorf("%s is inside a git repository", displayPath(resolved))
	}
	if err := folders.CheckDesklet(resolved); err != nil {
		return hoststate.Folder{}, err
	}

	label, err := uniqueLabel(cfg.Folders, "", resolved)
	if err != nil {
		return hoststate.Folder{}, err
	}
	return hoststate.Folder{Path: resolved, Label: label, InPlace: true, Own: true}, nil
}

func hasProjectFolder(cfg hoststate.Config) bool {
	for _, f := range cfg.Folders {
		if !f.Own {
			return true
		}
	}
	return false
}
