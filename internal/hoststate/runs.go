package hoststate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/sandbox"
)

type Run struct {
	Run       string               `json:"run"`
	HostID    string               `json:"hostId"`
	StartSeq  int64                `json:"startSeq"`
	Task      string               `json:"task"`
	Agent     string               `json:"agent"`
	Folder    string               `json:"folder"`
	Cwd       string               `json:"cwd"`
	DeskOnly  bool                 `json:"deskOnly,omitempty"`
	Worktree  string               `json:"worktree,omitempty"`
	Branch    string               `json:"branch,omitempty"`
	Runtime   string               `json:"runtime"`
	PID       int                  `json:"pid,omitempty"`
	PGID      int                  `json:"pgid,omitempty"`
	Start     uint64               `json:"start,omitempty"`
	Boot      string               `json:"boot,omitempty"`
	Process   string               `json:"process,omitempty"`
	SessionID string               `json:"sessionId,omitempty"`
	Refusal   string               `json:"refusal,omitempty"`
	WorkLog   string               `json:"workLog,omitempty"`
	Base      *Base                `json:"base,omitempty"`
	Protected *sandbox.GitWatch    `json:"protected,omitempty"`
	Frozen    []proc.Member        `json:"frozen,omitempty"`
	ReapOnly  bool                 `json:"reapOnly,omitempty"`
	Leftover  bool                 `json:"leftover,omitempty"`
	Waiting   bool                 `json:"waiting,omitempty"`
	Failed    *hostapi.RunStateReq `json:"failed,omitempty"`
	StartedAt time.Time            `json:"startedAt"`
}

func (d *Dir) runPath(run string) (string, error) {
	return d.idPath(run, "runs", run+".json")
}

func (d *Dir) SaveRun(r Run) error {
	path, err := d.runPath(r.Run)
	if err != nil {
		return err
	}
	return writeJSON(path, r)
}

func (d *Dir) Runs() ([]Run, error) {
	entries, err := os.ReadDir(filepath.Join(d.root, "runs"))
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}

	var runs []Run
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var r Run
		if err := readJSON(filepath.Join(d.root, "runs", e.Name()), &r); err != nil || r.Run == "" {
			r = Run{Run: strings.TrimSuffix(e.Name(), ".json")}
		}
		runs = append(runs, r)
	}

	sort.Slice(runs, func(i, j int) bool { return runs[i].StartSeq < runs[j].StartSeq })
	return runs, nil
}

func (d *Dir) DeleteRun(run string) error {
	path, err := d.runPath(run)
	if err != nil {
		return err
	}
	if err := d.removeSnapshot(run); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete run %s: %w", run, err)
	}
	return nil
}
