package hostapi

import (
	"fmt"
	"slices"
	"sort"
)

const (
	largeChangeKind  = "large_change"
	largeChangeLevel = "careful"
)

type ChangesReq struct {
	BaseRevision string        `json:"base_revision,omitempty"`
	Files        []ChangedFile `json:"files"`
	FilesChanged *int          `json:"files_changed,omitempty"`
	Signals      []Signal      `json:"signals"`
	Git          *RunGit       `json:"git,omitempty"`
}

type RunGit struct {
	Branches   []string          `json:"branches"`
	Tips       map[string]string `json:"tips,omitempty"`
	Head       string            `json:"head,omitempty"`
	BaseBranch string            `json:"base_branch,omitempty"`
	Remote     GitRemote         `json:"remote"`
}

type GitRemote struct {
	Name   string `json:"name,omitempty"`
	GitHub bool   `json:"github"`
}

type ChangedFile struct {
	Path         string   `json:"path"`
	Status       string   `json:"status"`
	OldPath      string   `json:"old_path,omitempty"`
	LinesAdded   int      `json:"lines_added"`
	LinesRemoved int      `json:"lines_removed"`
	Binary       bool     `json:"binary,omitempty"`
	Flags        []string `json:"flags,omitempty"`
}

type Signal struct {
	Kind   string   `json:"kind"`
	Level  string   `json:"level"`
	Detail string   `json:"detail"`
	Paths  []string `json:"paths,omitempty"`
}

// Fit lists flagged files first, then by lines changed; the files left out are counted in large_change.
func (r ChangesReq) Fit(maxBytes int) ChangesReq {
	total := len(r.Files)
	if total <= MaxChangedFiles && r.size() <= maxBytes {
		return r
	}

	order := make([]int, total)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := r.Files[order[i]], r.Files[order[j]]
		if fa, fb := len(a.Flags) > 0, len(b.Flags) > 0; fa != fb {
			return fa
		}
		return a.LinesAdded+a.LinesRemoved > b.LinesAdded+b.LinesRemoved
	})

	head := r.withFiles(nil, total, total)
	budget := maxBytes - head.size()
	keep := 0
	for keep < min(total, MaxChangedFiles) {
		n := r.fileSize(order[keep])
		if n > budget {
			break
		}
		budget -= n
		keep++
	}

	for {
		kept := slices.Clone(order[:keep])
		slices.Sort(kept)
		out := r.withFiles(kept, total, keep)
		if keep == 0 || out.size() <= maxBytes {
			return out
		}
		keep--
	}
}

func (r ChangesReq) withFiles(kept []int, total, listed int) ChangesReq {
	files := make([]ChangedFile, len(kept))
	for i, idx := range kept {
		files[i] = r.Files[idx]
	}

	note := fmt.Sprintf("%d files changed; the first %d are listed", total, listed)
	signals := slices.Clone(r.Signals)
	if i := slices.IndexFunc(signals, func(s Signal) bool { return s.Kind == largeChangeKind }); i >= 0 {
		if signals[i].Detail != "" {
			note = signals[i].Detail + "; " + note
		}
		signals[i].Detail = note
	} else {
		signals = append(signals, Signal{Kind: largeChangeKind, Level: largeChangeLevel, Detail: note})
	}

	return ChangesReq{BaseRevision: r.BaseRevision, Files: files, Signals: signals, Git: r.Git}
}

func (r ChangesReq) fileSize(i int) int {
	b, err := Marshal(r.Files[i])
	if err != nil {
		return 0
	}
	return len(b) + 1
}

func (r ChangesReq) size() int {
	b, err := Marshal(r.normalized())
	if err != nil {
		return 0
	}
	return len(b)
}

func (r ChangesReq) normalized() ChangesReq {
	if r.Files == nil {
		r.Files = []ChangedFile{}
	}
	if r.Signals == nil {
		r.Signals = []Signal{}
	}
	return r
}
