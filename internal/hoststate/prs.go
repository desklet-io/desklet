package hoststate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// watched until it is merged or closed
type PullRequest struct {
	Delivery string    `json:"delivery"`
	Folder   string    `json:"folder"`
	Remote   string    `json:"remote"`
	Number   int       `json:"number"`
	OpenedAt time.Time `json:"openedAt"`
	// the last state Desklet was told, without comments and log, and the comments already sent
	Reported string   `json:"reported,omitempty"`
	Seen     []string `json:"seen,omitempty"`
}

func (d *Dir) SavePR(p PullRequest) error {
	path, err := d.idPath(p.Delivery, "prs", p.Delivery+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, p)
}

func (d *Dir) DeletePR(delivery string) error {
	path, err := d.idPath(delivery, "prs", delivery+".json")
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete pull request record %s: %w", delivery, err)
	}
	return nil
}

func (d *Dir) PRs() ([]PullRequest, error) {
	entries, err := os.ReadDir(filepath.Join(d.root, "prs"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list pull requests: %w", err)
	}

	var list []PullRequest
	var errs []error
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok || !ValidID(id) {
			continue
		}
		var p PullRequest
		if err := readJSON(filepath.Join(d.root, "prs", e.Name()), &p); err != nil {
			errs = append(errs, err)
			continue
		}
		if p.Delivery == id {
			list = append(list, p)
		}
	}
	return list, errors.Join(errs...)
}
