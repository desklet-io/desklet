package hoststate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const deleteSuffix = "-delete"

type Delivery struct {
	ID         string              `json:"id"`
	Run        string              `json:"run"`
	Task       string              `json:"task"`
	Folder     string              `json:"folder"`
	Label      string              `json:"label"`
	Action     string              `json:"action"`
	Commit     bool                `json:"commit"`
	NewBranch  bool                `json:"newBranch,omitempty"`
	Source     string              `json:"source,omitempty"`
	SourceSHA  string              `json:"sourceSha,omitempty"`
	Target     string              `json:"target"`
	Message    string              `json:"message"`
	CommitMade string              `json:"commitMade,omitempty"`
	PR         *DeliveryPR         `json:"pr,omitempty"`
	Resolution *DeliveryResolution `json:"resolution,omitempty"`
	Conflict   *DeliveryConflict   `json:"conflict,omitempty"`
	Steps      []DeliveryStep      `json:"steps,omitempty"`
	End        string              `json:"end,omitempty"`
	Rev        int                 `json:"rev,omitempty"`
	StartedAt  time.Time           `json:"startedAt"`
}

type DeliveryPR struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Base  string `json:"base"`
}

type DeliveryResolution struct {
	Set string `json:"set,omitempty"`
	Run string `json:"run,omitempty"`
}

// the tips a conflict set was computed from; a resolution applies only while both are unchanged
type DeliveryConflict struct {
	Set    string `json:"set"`
	Target string `json:"target"`
	Source string `json:"source"`
}

// a step result is saved before it is posted, so a restart posts it again instead of redoing the step
type DeliveryStep struct {
	Step        string   `json:"step"`
	State       string   `json:"state"`
	CommitSHA   string   `json:"commitSha,omitempty"`
	MergeSHA    string   `json:"mergeSha,omitempty"`
	FastForward *bool    `json:"fastForward,omitempty"`
	PRURL       string   `json:"prUrl,omitempty"`
	PRNumber    int      `json:"prNumber,omitempty"`
	Set         string   `json:"set,omitempty"`
	Error       string   `json:"error,omitempty"`
	Files       []string `json:"files,omitempty"`
	Posted      bool     `json:"posted,omitempty"`
}

type BranchDelete struct {
	Delivery string    `json:"delivery"`
	Attempt  int       `json:"attempt"`
	Folder   string    `json:"folder"`
	Label    string    `json:"label"`
	Branch   string    `json:"branch"`
	Sha      string    `json:"sha"`
	Target   string    `json:"target"`
	State    string    `json:"state,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

func (d *Delivery) Result(step string) (DeliveryStep, bool) {
	i := slices.IndexFunc(d.Steps, func(s DeliveryStep) bool { return s.Step == step })
	if i < 0 {
		return DeliveryStep{}, false
	}
	return d.Steps[i], true
}

func (d *Delivery) SetResult(r DeliveryStep) {
	i := slices.IndexFunc(d.Steps, func(s DeliveryStep) bool { return s.Step == r.Step })
	if i < 0 {
		d.Steps = append(d.Steps, r)
		return
	}
	d.Steps[i] = r
}

func (d *Dir) SaveDelivery(v Delivery) error {
	path, err := d.idPath(v.ID, "deliveries", v.ID+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, v)
}

func (d *Dir) LoadDelivery(id string) (Delivery, bool, error) {
	path, err := d.idPath(id, "deliveries", id+".json")
	if err != nil {
		return Delivery{}, false, err
	}

	var v Delivery
	if err := readJSON(path, &v); err != nil {
		return Delivery{}, false, err
	}
	return v, v.ID != "", nil
}

func (d *Dir) DeleteDelivery(id string) error {
	return d.removeDelivery(id, id+".json")
}

func (d *Dir) Deliveries() ([]Delivery, error) {
	var list []Delivery
	err := d.eachDelivery(func(id string, del bool) error {
		if del {
			return nil
		}
		v, ok, err := d.LoadDelivery(id)
		if ok {
			list = append(list, v)
		}
		return err
	})
	return list, err
}

func (d *Dir) SaveBranchDelete(b BranchDelete) error {
	path, err := d.idPath(b.Delivery, "deliveries", b.Delivery+deleteSuffix+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, b)
}

func (d *Dir) LoadBranchDelete(delivery string) (BranchDelete, bool, error) {
	path, err := d.idPath(delivery, "deliveries", delivery+deleteSuffix+".json")
	if err != nil {
		return BranchDelete{}, false, err
	}

	var b BranchDelete
	if err := readJSON(path, &b); err != nil {
		return BranchDelete{}, false, err
	}
	return b, b.Delivery != "", nil
}

func (d *Dir) DeleteBranchDelete(delivery string) error {
	return d.removeDelivery(delivery, delivery+deleteSuffix+".json")
}

func (d *Dir) BranchDeletes() ([]BranchDelete, error) {
	var list []BranchDelete
	err := d.eachDelivery(func(id string, del bool) error {
		if !del {
			return nil
		}
		b, ok, err := d.LoadBranchDelete(id)
		if ok {
			list = append(list, b)
		}
		return err
	})
	return list, err
}

type deliveryMerge struct {
	Merge string `json:"merge"`
}

func (d *Dir) SaveDeliveryMerge(id, sha string) error {
	path, err := d.idPath(id, "deliveries", "merges", id+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, deliveryMerge{Merge: sha})
}

func (d *Dir) LoadDeliveryMerge(id string) (string, error) {
	path, err := d.idPath(id, "deliveries", "merges", id+".json")
	if err != nil {
		return "", err
	}

	var m deliveryMerge
	err = readJSON(path, &m)
	return m.Merge, err
}

func (d *Dir) DeleteDeliveryMerge(id string) error {
	return d.removeDelivery(id, filepath.Join("merges", id+".json"))
}

func (d *Dir) eachDelivery(fn func(id string, del bool) error) error {
	entries, err := os.ReadDir(filepath.Join(d.root, "deliveries"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list deliveries: %w", err)
	}

	var errs []error
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok {
			continue
		}
		id, del := strings.CutSuffix(name, deleteSuffix)
		if err := fn(id, del); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *Dir) removeDelivery(id, name string) error {
	path, err := d.idPath(id, "deliveries", name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete delivery record %s: %w", id, err)
	}
	return nil
}
