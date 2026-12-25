package changes

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"
)

const statTimeout = 2 * time.Minute

type Stamp struct {
	Size  int64
	Mtime int64
	Ctime int64
	Mode  fs.FileMode
}

type Manifest map[string]Stamp

func Stat(ctx context.Context, opts Opts) (Manifest, error) {
	limit := opts.MaxEntries
	if limit <= 0 {
		limit = maxEntries
	}

	ctx, cancel := context.WithTimeout(ctx, statTimeout)
	defer cancel()

	m := Manifest{}
	err := walkFolder(ctx, opts.Dir, opts.Ignore, func(rel string, d fs.DirEntry) error {
		if len(m) >= limit {
			return ErrTooLarge
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		m[rel] = Stamp{Size: fi.Size(), Mtime: fi.ModTime().UnixNano(), Ctime: ctime(fi), Mode: fi.Mode()}
		return nil
	}, nil)
	return m, err
}

func Changed(a, b Manifest) []string {
	var paths []string
	for p, s := range a {
		if t, ok := b[p]; !ok || t != s {
			paths = append(paths, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths
}
