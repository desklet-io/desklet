package hoststate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	HomeOwner  = "owner"
	HomeShared = "shared"

	homeSessionsKeep = 50
)

var homeCaches = []string{"Library/Caches", ".cache", ".npm", ".bun/install/cache", "go/pkg/mod"}

type HomeKey struct {
	Runtime, Agent, Task, Class string
}

type HomeRecord struct {
	Sessions []string          `json:"sessions,omitempty"`
	Ways     map[string]string `json:"ways,omitempty"`
	Busy     map[string]string `json:"busy,omitempty"`
	UsedAt   time.Time         `json:"usedAt"`
}

func (rec HomeRecord) busy(sameBoot func(string) bool) bool {
	for _, boot := range rec.Busy {
		if sameBoot(boot) {
			return true
		}
	}
	return false
}

func (d *Dir) TaskHome(k HomeKey, run, boot string) (string, error) {
	dir, err := d.homePath(k)
	if err != nil {
		return "", err
	}
	if boot == "" {
		return "", errors.New("a program home needs the computer's boot")
	}

	mu := d.homeLock(dir)
	mu.Lock()
	defer mu.Unlock()
	d.homesMu.Lock()
	defer d.homesMu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create program home: %w", err)
	}

	var rec HomeRecord
	if err := readJSON(dir+".json", &rec); err != nil {
		return "", err
	}
	if rec.Busy == nil {
		rec.Busy = map[string]string{}
	}
	rec.Busy[run] = boot
	rec.UsedAt = time.Now()
	if err := writeJSON(dir+".json", rec); err != nil {
		return "", err
	}
	return dir, nil
}

func (d *Dir) ReleaseHome(k HomeKey, run string) error {
	dir, err := d.homePath(k)
	if err != nil {
		return err
	}

	d.homesMu.Lock()
	defer d.homesMu.Unlock()

	var rec HomeRecord
	if err := readJSON(dir+".json", &rec); err != nil {
		return err
	}
	if _, ok := rec.Busy[run]; !ok {
		return nil
	}
	delete(rec.Busy, run)
	return writeJSON(dir+".json", rec)
}

func (d *Dir) homeLock(dir string) *sync.Mutex {
	mu, _ := d.homeLocks.LoadOrStore(dir, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func (d *Dir) AddHomeSession(k HomeKey, session, way string) error {
	dir, err := d.homePath(k)
	if err != nil {
		return err
	}
	if session == "" {
		return errors.New("empty session id")
	}

	d.homesMu.Lock()
	defer d.homesMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("create program home: %w", err)
	}

	var rec HomeRecord
	if err := readJSON(dir+".json", &rec); err != nil {
		return err
	}
	known := slices.Contains(rec.Sessions, session)
	rec.Sessions = append(slices.DeleteFunc(rec.Sessions, func(s string) bool { return s == session }), session)
	if len(rec.Sessions) > homeSessionsKeep {
		rec.Sessions = rec.Sessions[len(rec.Sessions)-homeSessionsKeep:]
	}
	if rec.Ways == nil {
		rec.Ways = map[string]string{}
	}
	if !known {
		rec.Ways[session] = way
	}
	for s := range rec.Ways {
		if !slices.Contains(rec.Sessions, s) {
			delete(rec.Ways, s)
		}
	}
	if rec.UsedAt.IsZero() {
		rec.UsedAt = time.Now()
	}
	return writeJSON(dir+".json", rec)
}

func (d *Dir) HomeSessionWay(k HomeKey, session string) (way string, known bool, err error) {
	dir, err := d.homePath(k)
	if err != nil {
		return "", false, err
	}

	d.homesMu.Lock()
	defer d.homesMu.Unlock()
	var rec HomeRecord
	if err := readJSON(dir+".json", &rec); err != nil {
		return "", false, err
	}
	return rec.Ways[session], slices.Contains(rec.Sessions, session), nil
}

func (d *Dir) FindHomeSession(runtime, agent, task, session string) (HomeKey, bool, error) {
	for _, class := range []string{HomeOwner, HomeShared} {
		k := HomeKey{Runtime: runtime, Agent: agent, Task: task, Class: class}
		dir, err := d.homePath(k)
		if err != nil {
			return HomeKey{}, false, err
		}

		var rec HomeRecord
		if err := readJSON(dir+".json", &rec); err != nil {
			return HomeKey{}, false, err
		}
		if slices.Contains(rec.Sessions, session) {
			return k, true, nil
		}
	}
	return HomeKey{}, false, nil
}

func (d *Dir) PruneHomes(before time.Time, maxBytes int64, inUse, sameBoot func(string) bool) error {
	dirs, err := filepath.Glob(filepath.Join(d.root, "homes", "*", "*", "*", "*"))
	if err != nil {
		return fmt.Errorf("list program homes: %w", err)
	}

	type kept struct {
		path   string
		usedAt time.Time
		size   int64
	}
	var homes []kept
	var total int64
	var errs []error
	for _, p := range dirs {
		if strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".tmp") {
			continue
		}

		removed, busy, err := d.pruneHome(p, inUse, sameBoot, func(rec HomeRecord) bool {
			return rec.UsedAt.IsZero() || rec.UsedAt.Before(before)
		})
		if err != nil {
			errs = append(errs, err)
		}
		if removed {
			continue
		}

		size := treeSize(p)
		total += size
		if !busy {
			homes = append(homes, kept{path: p, usedAt: homeRecord(p).UsedAt, size: size})
		}
	}

	slices.SortFunc(homes, func(a, b kept) int { return a.usedAt.Compare(b.usedAt) })
	for _, h := range homes {
		if total <= maxBytes {
			break
		}
		removed, _, err := d.pruneHome(h.path, inUse, sameBoot, func(HomeRecord) bool { return true })
		if err != nil {
			errs = append(errs, err)
		}
		if removed {
			total -= h.size
		}
	}
	return errors.Join(errs...)
}

func (d *Dir) pruneHome(p string, inUse, sameBoot func(string) bool, stale func(HomeRecord) bool) (removed,
	busy bool, err error) {
	mu := d.homeLock(p)
	mu.Lock()
	defer mu.Unlock()

	d.homesMu.Lock()
	var rec HomeRecord
	err = readJSON(p+".json", &rec)
	busy = err != nil || inUse(p) || rec.busy(sameBoot)
	d.homesMu.Unlock()

	switch {
	case err != nil:
		return false, true, err
	case busy:
		return false, true, nil
	case stale(rec):
		if err := removeHome(p); err != nil {
			return false, false, err
		}
		return true, false, nil
	}
	return false, false, clearHomeCaches(p)
}

func homeRecord(p string) HomeRecord {
	var rec HomeRecord
	if err := readJSON(p+".json", &rec); err != nil {
		return HomeRecord{}
	}
	return rec
}

func removeHome(p string) error {
	if err := os.RemoveAll(p); err != nil {
		root, rerr := os.OpenRoot(p)
		if rerr != nil {
			return fmt.Errorf("remove program home: %w", err)
		}
		makeWritable(root, ".")
		_ = root.Close()
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("remove program home: %w", err)
		}
	}
	if err := os.Remove(p + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove program home record: %w", err)
	}
	return nil
}

func clearHomeCaches(home string) error {
	root, err := os.OpenRoot(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open program home: %w", err)
	}
	defer root.Close()

	var errs []error
	for _, p := range homeCaches {
		if root.RemoveAll(filepath.FromSlash(p)) == nil {
			continue
		}
		makeWritable(root, p)
		if err := root.RemoveAll(filepath.FromSlash(p)); err != nil {
			errs = append(errs, fmt.Errorf("clear %s in program home: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

// a Go module cache has 0555 folders, which RemoveAll cannot empty
func makeWritable(root *os.Root, name string) {
	_ = fs.WalkDir(root.FS(), name, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return nil //nolint:nilerr // RemoveAll reports what stays
		}

		info, err := e.Info()
		if err == nil && info.Mode().Perm()&0o700 != 0o700 {
			_ = root.Chmod(filepath.FromSlash(p), info.Mode().Perm()|0o700)
		}
		return nil
	})
}

func treeSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil //nolint:nilerr // an unreadable entry is not counted
		}
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func (d *Dir) RemoveLegacyHomes() error {
	dirs, err := filepath.Glob(filepath.Join(d.root, "runtimes", "*", "homes"))
	if err != nil {
		return fmt.Errorf("list legacy program homes: %w", err)
	}

	for _, p := range dirs {
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("remove legacy program homes: %w", err)
		}
	}
	return nil
}

func (d *Dir) homePath(k HomeKey) (string, error) {
	if k.Class != HomeOwner && k.Class != HomeShared {
		return "", fmt.Errorf("invalid home class %q", k.Class)
	}
	for _, id := range []string{k.Runtime, k.Agent, k.Task} {
		if !idPattern.MatchString(id) {
			return "", fmt.Errorf("invalid id %q", id)
		}
	}
	return filepath.Join(d.root, "homes", k.Runtime, k.Class, k.Agent, k.Task), nil
}
