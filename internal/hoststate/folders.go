package hoststate

import (
	"fmt"
	"path/filepath"
	"strings"
)

func ResolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func (d *Dir) CheckRemovable(f Folder) error {
	if f.Own {
		return fmt.Errorf("%s is the computer's own folder, where agents without a project work: it stays", f.Label)
	}

	recs, err := d.Runs()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if within(f.Path, r.Cwd) || within(ResolvePath(f.Path), ResolvePath(r.Cwd)) {
			return fmt.Errorf("an agent is working in %s; remove it once the task ends", f.Label)
		}
	}
	return nil
}

func within(parent, p string) bool {
	rel, err := filepath.Rel(parent, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
