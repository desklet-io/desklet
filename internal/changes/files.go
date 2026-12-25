package changes

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

const maxPath = 1024

const (
	StatusAdded    = "added"
	StatusModified = "modified"
	StatusDeleted  = "deleted"
	StatusRenamed  = "renamed"
)

type File struct {
	Path    string
	OldPath string
	Status  string
	Added   int
	Removed int
	Binary  bool
	Mode    string
	Flags   []string
}

type nameStatus struct {
	status, oldPath, path string
}

type numStat struct {
	added, removed int
	binary         bool
	oldPath, path  string
}

func parseNameStatus(out []byte) ([]nameStatus, error) {
	fields := splitZ(out)

	var list []nameStatus
	for i := 0; i < len(fields); {
		code := fields[i]
		if code == "" {
			return nil, fmt.Errorf("parse name-status: empty status at %d", i)
		}

		switch code[0] {
		case 'R', 'C':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("parse name-status: short %s entry", code)
			}
			list = append(list, nameStatus{status: code[:1], oldPath: fields[i+1], path: fields[i+2]})
			i += 3
		default:
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("parse name-status: short %s entry", code)
			}
			list = append(list, nameStatus{status: code[:1], path: fields[i+1]})
			i += 2
		}
	}
	return list, nil
}

func parseNumStat(out []byte) ([]numStat, error) {
	fields := splitZ(out)

	var list []numStat
	for i := 0; i < len(fields); i++ {
		parts := strings.SplitN(fields[i], "\t", 3)
		if len(parts) != 3 {
			return nil, fmt.Errorf("parse numstat: bad entry %q", fields[i])
		}

		st := numStat{path: parts[2]}
		if parts[0] == "-" && parts[1] == "-" {
			st.binary = true
		} else {
			var errA, errR error
			st.added, errA = strconv.Atoi(parts[0])
			st.removed, errR = strconv.Atoi(parts[1])
			if errA != nil || errR != nil {
				return nil, fmt.Errorf("parse numstat: bad counts %q", fields[i])
			}
		}

		if st.path == "" {
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("parse numstat: short rename entry")
			}
			st.oldPath, st.path = fields[i+1], fields[i+2]
			i += 2
		}
		list = append(list, st)
	}
	return list, nil
}

func joinFiles(names []nameStatus, stats []numStat) ([]File, error) {
	files := make([]File, 0, len(names))
	j := 0
	for _, n := range names {
		f := File{Path: n.path, OldPath: n.oldPath, Status: status(n.status)}

		// numstat leaves out an entry whose two blobs read the same, which only a lying object can cause
		if j < len(stats) && stats[j].path == n.path && stats[j].oldPath == n.oldPath {
			f.Added, f.Removed, f.Binary = stats[j].added, stats[j].removed, stats[j].binary
			j++
		}
		files = append(files, f)
	}

	if j != len(stats) {
		return nil, fmt.Errorf("join files: %q has counts but no status", stats[j].path)
	}
	return files, nil
}

func cleanPaths(files []File) (out []File, skipped int) {
	seen := map[string]bool{}
	for _, f := range files {
		f.Path = strings.ToValidUTF8(f.Path, "\uFFFD")
		f.OldPath = strings.ToValidUTF8(f.OldPath, "\uFFFD")
		if len(f.Path) > maxPath || len(f.OldPath) > maxPath || seen[f.Path] {
			skipped++
			continue
		}
		seen[f.Path] = true
		out = append(out, f)
	}
	return out, skipped
}

func status(code string) string {
	switch code {
	case "A":
		return StatusAdded
	case "D":
		return StatusDeleted
	case "R":
		return StatusRenamed
	default:
		return StatusModified
	}
}

func splitZ(out []byte) []string {
	out = bytes.TrimSuffix(out, []byte{0})
	if len(out) == 0 {
		return nil
	}
	return strings.Split(string(out), "\x00")
}
