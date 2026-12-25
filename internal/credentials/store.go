package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/desklet-io/desklet/internal/atomicfile"
)

const (
	fileName     = "credentials.json"
	lockName     = "credentials.lock"
	lockInterval = 50 * time.Millisecond
)

var ErrNotLoggedIn = errors.New("not logged in: run `desklet login`")

var ErrNotWritable = errors.New("the credentials folder is not writable")

type Credentials struct {
	Server       string    `json:"server"`
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	ExpiresAt    time.Time `json:"expiresAt"`
	Reconnect    string    `json:"reconnect,omitempty"`
}

// DefaultDir avoids os.UserConfigDir, which is ~/Library/Application Support on macOS.
func DefaultDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "desklet"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home dir: %w", err)
	}
	return filepath.Join(home, ".config", "desklet"), nil
}

type Store struct {
	dir string
}

func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

func (s *Store) path() string {
	return filepath.Join(s.dir, fileName)
}

func (s *Store) Load() (Credentials, error) {
	data, err := atomicfile.Read(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return Credentials{}, ErrNotLoggedIn
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("read credentials: %w", err)
	}
	var c Credentials
	if err := json.Unmarshal(data, &c); err != nil {
		return Credentials{}, fmt.Errorf("decode credentials %s: %w", s.path(), err)
	}
	return c, nil
}

func (s *Store) Save(c Credentials) error {
	p, err := s.prepare()
	if err != nil {
		return err
	}
	defer p.abort()
	return p.commit(c)
}

type pendingSave struct {
	file *atomicfile.Pending
}

func (s *Store) prepare() (*pendingSave, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNotWritable, s.dir, err)
	}
	if err := protectDir(s.dir); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNotWritable, s.dir, err)
	}

	f, err := atomicfile.Create(s.path())
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNotWritable, s.dir, err)
	}
	return &pendingSave{file: f}, nil
}

func (p *pendingSave) commit(c Credentials) error {
	data, err := json.MarshalIndent(c, "", "  ") //nolint:gosec // writing the tokens to the 0600 file is the point
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	if err := p.file.Commit(data); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	return nil
}

func (p *pendingSave) abort() {
	p.file.Abort()
}

func (s *Store) Delete() error {
	if err := atomicfile.Remove(s.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete credentials: %w", err)
	}
	return nil
}

func (s *Store) Lock(ctx context.Context) (unlock func(), err error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}
	if err := protectDir(s.dir); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNotWritable, s.dir, err)
	}

	fl := flock.New(filepath.Join(s.dir, lockName))
	if _, err := fl.TryLockContext(ctx, lockInterval); err != nil {
		return nil, fmt.Errorf("lock credentials: %w", err)
	}
	return func() { _ = fl.Unlock() }, nil
}
