package hoststate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Key struct {
	Kind    string    `json:"kind"`
	Value   string    `json:"value"`
	SavedAt time.Time `json:"savedAt"`
}

func (d *Dir) LoadKey(runtime string) (Key, bool, error) {
	path, err := d.keyPath(runtime)
	if err != nil {
		return Key{}, false, err
	}

	var k Key
	if err := readJSON(path, &k); err != nil {
		return Key{}, false, err
	}
	return k, k.Value != "", nil
}

func (d *Dir) SaveKey(runtime string, k Key) error {
	path, err := d.keyPath(runtime)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the runtime folder: %w", err)
	}
	return writeJSON(path, k)
}

func (d *Dir) RemoveKey(runtime string) error {
	path, err := d.keyPath(runtime)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the key: %w", err)
	}
	return nil
}

func (d *Dir) keyPath(runtime string) (string, error) {
	return d.idPath(runtime, "runtimes", runtime, "key.json")
}

func (d *Dir) Adapters() string {
	return filepath.Join(d.root, "adapters")
}

func (d *Dir) NPMCache() string {
	return filepath.Join(d.root, "npm-cache")
}
