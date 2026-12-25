package hoststate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/gofrs/flock"

	"github.com/desklet-io/desklet/internal/netproxy"
)

const lockInterval = 50 * time.Millisecond

type Config struct {
	Revision             int        `json:"revision"`
	Name                 string     `json:"name,omitempty"`
	UnprotectedAllowedAt *time.Time `json:"unprotectedAllowedAt,omitempty"`
	FullAccessAllowedAt  *time.Time `json:"fullAccessAllowedAt,omitempty"`
	Protection           Protection `json:"protection"`
	Folders              []Folder   `json:"folders"`
	OwnFolderDone        bool       `json:"ownFolderDone,omitempty"`
}

type Protection struct {
	Off     bool     `json:"off"`
	Network string   `json:"network,omitempty"`
	Read    []string `json:"read,omitempty"`
}

func (p Protection) NetworkRule() string {
	if p.Network == "" {
		return netproxy.NetworkModel
	}
	return p.Network
}

type Folder struct {
	Path    string `json:"path"`
	Label   string `json:"label"`
	Git     bool   `json:"git"`
	InPlace bool   `json:"in_place"`
	Own     bool   `json:"own,omitempty"`
	Rules   string `json:"rules,omitempty"`
	Deliver string `json:"deliver,omitempty"`
}

const (
	DeliverNone  = "none"
	DeliverMerge = "merge"
	DeliverPush  = "push"
	DeliverPR    = "pr"
)

var deliverLimits = []string{DeliverNone, DeliverMerge, DeliverPush, DeliverPR}

func ValidDeliver(v string) bool {
	return slices.Contains(deliverLimits, v)
}

func (f Folder) Copies() bool {
	return f.Git && !f.InPlace
}

func (f Folder) DeliverLimit() string {
	if f.Deliver == "" {
		return DeliverPR
	}
	return f.Deliver
}

func (f Folder) Allows(limit string) bool {
	return slices.Index(deliverLimits, f.DeliverLimit()) >= slices.Index(deliverLimits, limit)
}

func (d *Dir) configPath() string {
	return filepath.Join(d.root, "config.json")
}

func (d *Dir) LoadConfig() (Config, error) {
	var c Config
	if err := readJSON(d.configPath(), &c); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (d *Dir) UpdateConfig(ctx context.Context, fn func(*Config) error) (Config, error) {
	fl := flock.New(filepath.Join(d.root, "config.lock"))
	if _, err := fl.TryLockContext(ctx, lockInterval); err != nil {
		return Config{}, fmt.Errorf("lock config: %w", err)
	}
	defer fl.Unlock() //nolint:errcheck // the lock dies with the file handle

	c, err := d.LoadConfig()
	if err != nil {
		return Config{}, err
	}
	if err := fn(&c); err != nil {
		return Config{}, err
	}

	c.Revision++
	if err := writeJSON(d.configPath(), c); err != nil {
		return Config{}, err
	}
	return c, nil
}

type Service struct {
	Path string `json:"path"`
	Exe  string `json:"exe,omitempty"`
}

func (d *Dir) LoadService() (Service, error) {
	var s Service
	if err := readJSON(filepath.Join(d.root, "service.json"), &s); err != nil {
		return Service{}, err
	}
	return s, nil
}

func (d *Dir) SaveService(s Service) error {
	return writeJSON(filepath.Join(d.root, "service.json"), s)
}

type Connection struct {
	Generation  string    `json:"generation"`
	ConnectedAt time.Time `json:"connectedAt"`
}

func (d *Dir) LoadConnection() (Connection, error) {
	var c Connection
	if err := readJSON(filepath.Join(d.root, "connection.json"), &c); err != nil {
		return Connection{}, err
	}
	return c, nil
}

func (d *Dir) NewConnection() (Connection, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return Connection{}, fmt.Errorf("new generation: %w", err)
	}

	c := Connection{Generation: hex.EncodeToString(b), ConnectedAt: time.Now().UTC()}
	if err := writeJSON(filepath.Join(d.root, "connection.json"), c); err != nil {
		return Connection{}, err
	}
	return c, nil
}
