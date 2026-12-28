package hoststate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/desklet-io/desklet/internal/atomicfile"
	"github.com/desklet-io/desklet/internal/credentials"
)

var (
	ErrLocked = errors.New("another desklet host is running")

	idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

func DefaultDir() (string, error) {
	if runtime.GOOS == "windows" {
		// %LocalAppData%: a roaming profile must never copy the host credential to another machine
		local, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("find local app data: %w", err)
		}
		return filepath.Join(local, "Desklet", "host"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home dir: %w", err)
	}
	return filepath.Join(home, ".desklet", "host"), nil
}

type Dir struct {
	root      string
	homesMu   sync.Mutex
	homeLocks sync.Map

	protectedWorkMu  sync.Mutex
	sessionFoldersMu sync.Mutex
}

func Open(root string) (*Dir, error) {
	for _, d := range []string{root, filepath.Join(root, "runs"), filepath.Join(root, "runtimes"),
		filepath.Join(root, "tmp"), filepath.Join(root, "logs", "runs"), filepath.Join(root, "worktrees"),
		filepath.Join(root, "copies"), filepath.Join(root, "deliveries"), filepath.Join(root, "deliveries", "merges"),
		filepath.Join(root, "indexes"), filepath.Join(root, "bases"), filepath.Join(root, "prs"),
		filepath.Join(root, "snapshots"), filepath.Join(root, "homes")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("create host dir: %w", err)
		}
	}
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // a directory, owner only
		return nil, fmt.Errorf("protect host dir: %w", err)
	}
	return &Dir{root: root}, nil
}

func (d *Dir) Root() string {
	return d.root
}

func (d *Dir) CustomRoot() string {
	def, err := DefaultDir()
	if err == nil && filepath.Clean(d.root) == filepath.Clean(def) {
		return ""
	}
	if abs, err := filepath.Abs(d.root); err == nil {
		return abs
	}
	return d.root
}

func (d *Dir) Store() *credentials.Store {
	return credentials.NewStore(d.root)
}

func (d *Dir) Lock() (unlock func(), err error) {
	fl := flock.New(filepath.Join(d.root, "host.lock"))
	ok, err := fl.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock host: %w", err)
	}
	if !ok {
		return nil, ErrLocked
	}
	return func() { _ = fl.Unlock() }, nil
}

func (d *Dir) RuntimeHome(id string) (string, error) {
	return d.idPath(id, "runtimes", id)
}

func (d *Dir) RuntimesChanged() string {
	return filepath.Join(d.root, "runtimes", ".changed")
}

func (d *Dir) MarkRuntimesChanged() error {
	return WriteFile(d.RuntimesChanged(), nil)
}

func (d *Dir) RunTemp(run string) (string, error) {
	return d.idPath(run, "tmp", run)
}

func (d *Dir) OfferTemp(rt string) (string, error) {
	// a dot never appears in a run id, so no run's temp folder can be this one
	return d.idPath(rt, "tmp", ".offers", rt)
}

func (d *Dir) KeepRunTemp(run, boot string) error {
	path, err := d.idPath(run, "tmp", run+".boot")
	if err != nil {
		return err
	}
	return WriteFile(path, []byte(boot))
}

func (d *Dir) RemoveKeptTemps(sameBoot func(boot string) bool) error {
	marks, err := filepath.Glob(filepath.Join(d.root, "tmp", "*.boot"))
	if err != nil {
		return fmt.Errorf("list kept temp folders: %w", err)
	}

	for _, mark := range marks {
		boot, err := atomicfile.Read(mark)
		if err != nil || sameBoot(string(boot)) {
			continue
		}
		if err := os.RemoveAll(strings.TrimSuffix(mark, ".boot")); err != nil {
			return fmt.Errorf("remove a kept temp folder: %w", err)
		}
		if err := os.Remove(mark); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove a kept temp folder's mark: %w", err)
		}
	}
	return nil
}

func (d *Dir) LogPath() string {
	return filepath.Join(d.root, "logs", "host.log")
}

func (d *Dir) RunLogPath(run string) (string, error) {
	return d.idPath(run, "logs", "runs", run+".log")
}

func (d *Dir) OfferLogPath(rt string) (string, error) {
	path, err := d.idPath(rt, "logs", "offers", rt+".log")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create the offer log dir: %w", err)
	}
	return path, nil
}

func (d *Dir) PruneRunLogs(before time.Time) error {
	dir := filepath.Join(d.root, "logs", "runs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list run logs: %w", err)
	}

	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || !info.ModTime().Before(before) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove run log: %w", err)
		}
	}
	return nil
}

func (d *Dir) idPath(id string, elem ...string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("invalid id %q", id)
	}
	return filepath.Join(append([]string{d.root}, elem...)...), nil
}

func (d *Dir) LoadOffer(id, way string, v any) error {
	path, err := d.offerPath(id, way)
	if err != nil {
		return err
	}
	return readJSON(path, v)
}

func (d *Dir) SaveOffer(id, way string, v any) error {
	path, err := d.offerPath(id, way)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the runtime folder: %w", err)
	}
	return writeJSON(path, v)
}

func (d *Dir) offerPath(id, way string) (string, error) {
	if way == "" {
		return d.idPath(id, "runtimes", id, "offer.json")
	}
	if !ValidID(way) {
		return "", fmt.Errorf("invalid way %q", way)
	}
	return d.idPath(id, "runtimes", id, "offer-"+way+".json")
}
