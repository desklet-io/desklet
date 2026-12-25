package hoststate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/desklet-io/desklet/internal/hostapi"
)

const maxEnded = 500

type Sync struct {
	HostID      string        `json:"hostId"`
	Cursor      int64         `json:"cursor"`
	PendingAcks []hostapi.Ack `json:"pendingAcks"`
	Ended       []string      `json:"ended"`
}

func (s *Sync) End(run string) {
	if s.IsEnded(run) {
		return
	}
	s.Ended = append(s.Ended, run)
	if len(s.Ended) > maxEnded {
		s.Ended = slices.Clone(s.Ended[len(s.Ended)-maxEnded:])
	}
}

func (s *Sync) IsEnded(run string) bool {
	return slices.Contains(s.Ended, run)
}

func (d *Dir) syncPath() string {
	return filepath.Join(d.root, "sync.json")
}

func (d *Dir) LoadSync() (Sync, error) {
	var s Sync
	if err := readJSON(d.syncPath(), &s); err != nil {
		return Sync{}, err
	}
	return s, nil
}

func (d *Dir) RemoveSync() error {
	if err := os.Remove(d.syncPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove sync state: %w", err)
	}
	return nil
}

func (d *Dir) SaveSync(s Sync) error {
	return writeJSON(d.syncPath(), s)
}
