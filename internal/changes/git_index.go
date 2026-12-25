package changes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/desklet-io/desklet/internal/atomicfile"
)

func (b *Base) loadIndex(ctx context.Context, persistent string) (bool, error) {
	g := b.git()

	// another run may replace the index meanwhile: the time is read first, so it is never newer than the data
	var data []byte
	var saved time.Time
	err := atomicfile.Retry(func() error {
		fi, err := os.Stat(persistent)
		if err != nil {
			return err
		}
		saved = fi.ModTime()
		data, err = os.ReadFile(persistent)
		return err
	})
	switch {
	case err == nil:
		if err := os.WriteFile(g.index, data, 0o600); err != nil {
			return false, fmt.Errorf("copy index: %w", err)
		}
		return true, setMtime(g.index, saved)
	case !errors.Is(err, os.ErrNotExist):
		return false, fmt.Errorf("read index: %w", err)
	}
	return false, b.resetIndex(ctx, g)
}

func (b *Base) resetIndex(ctx context.Context, g *gitCmd) error {
	var err error
	if b.Head == "" {
		_, err = g.run(ctx, nil, "read-tree", "--empty")
	} else {
		_, err = g.run(ctx, nil, "read-tree", b.Head)
	}
	return err
}

func saveIndex(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("read index: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return fmt.Errorf("make index dir: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(to), filepath.Base(to)+".*.tmp")
	if err != nil {
		return fmt.Errorf("make index file: %w", err)
	}
	defer os.Remove(tmp.Name())

	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write index: %w", err)
	}

	fi, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("stat index: %w", err)
	}
	if err := setMtime(tmp.Name(), fi.ModTime()); err != nil {
		return err
	}
	if err := atomicfile.Retry(func() error { return os.Rename(tmp.Name(), to) }); err != nil {
		return fmt.Errorf("save index: %w", err)
	}
	return nil
}

// git trusts an entry as clean only when it is older than the index file, so a copy keeps the original's mtime
func setMtime(path string, at time.Time) error {
	if err := os.Chtimes(path, at, at); err != nil {
		return fmt.Errorf("keep index time: %w", err)
	}
	return nil
}
