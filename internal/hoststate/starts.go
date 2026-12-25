package hoststate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const maxStarts = 20

func (d *Dir) startsPath() string {
	return filepath.Join(d.root, "starts.json")
}

func (d *Dir) RecordStart(now, since time.Time) (recent int, err error) {
	var starts []time.Time
	if err := readJSON(d.startsPath(), &starts); err != nil {
		return 0, err
	}

	starts = slices.DeleteFunc(starts, func(t time.Time) bool { return t.Before(since) })
	starts = append(starts, now)
	if len(starts) > maxStarts {
		starts = starts[len(starts)-maxStarts:]
	}
	return len(starts), writeJSON(d.startsPath(), starts)
}

func (d *Dir) ClearStarts() error {
	if err := os.Remove(d.startsPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) sessionPath() string {
	return filepath.Join(d.root, "session.json")
}

// a clock stepped back must not make a restart sort below the last start the server accepted, which it reads as a clone
func (d *Dir) NextSessionStart(now time.Time) (time.Time, error) {
	var last time.Time
	err := readJSON(d.sessionPath(), &last)
	if !last.Before(now) {
		return last.Add(time.Nanosecond), err
	}
	return now, err
}

func (d *Dir) AcceptSessionStart(start time.Time) error {
	var last time.Time
	if err := readJSON(d.sessionPath(), &last); err == nil && !start.After(last) {
		return nil
	}
	return writeJSON(d.sessionPath(), start)
}
