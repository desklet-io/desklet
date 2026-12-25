package report

import (
	"encoding/json"
	"slices"
	"sort"
)

type Facts struct {
	Title       string
	Instruction string
	Files       []File
	Attention   string
	Signals     []Signal
	Remarks     []string
}

func Merge(a Agent, f Facts) Report {
	notes := make(map[string]AgentFile, len(a.Files))
	for _, af := range a.Files {
		notes[af.Path] = af
	}

	files := make([]File, len(f.Files))
	for i, file := range f.Files {
		af := notes[file.Path]
		file.Purpose, file.Note = af.Purpose, af.Note
		files[i] = file
	}

	var remarks []Remark
	for _, m := range a.Remarks {
		if slices.Contains(f.Remarks, m.ID) {
			remarks = append(remarks, m)
		}
	}

	return Report{
		Schema:       Schema,
		Asked:        asked(f),
		Outcome:      a.Outcome,
		Summary:      a.Summary,
		WorthKnowing: a.WorthKnowing,
		How:          a.How,
		Changes:      Changes{Overview: a.Overview, Files: files, Flows: a.Flows},
		Attention:    Attention{Level: f.Attention, Signals: f.Signals},
		Diagram:      a.Diagram,
		Checks:       a.Checks,
		Remarks:      remarks,
		Questions:    a.Questions,
		PullRequest:  a.PullRequest,
	}
}

func Fit(r Report, maxBytes, maxFiles int) Report {
	files := slices.Clone(topFiles(r.Changes.Files, maxFiles))
	r.Changes.Files = files

	steps := []func(){
		func() {
			for i := range files {
				files[i].Note = ""
			}
		},
		func() {
			for i := range files {
				if len(files[i].Flags) == 0 {
					files[i].Purpose = ""
				}
			}
		},
		func() {
			r.Changes.Files = slices.DeleteFunc(files, func(f File) bool { return len(f.Flags) == 0 })
		},
		func() { r.How = r.How[:min(len(r.How), 10)] },
		func() { r.Diagram, r.Changes.Flows = nil, nil },
		func() {
			if r.PullRequest != nil {
				pr := *r.PullRequest
				pr.Body = ""
				r.PullRequest = &pr
			}
		},
		func() {
			r.Checks = slices.Clone(r.Checks)
			for i := range r.Checks {
				r.Checks[i].Command = ""
			}
		},
		func() {
			r.Remarks = slices.Clone(r.Remarks)
			for i := range r.Remarks {
				r.Remarks[i].Note = ""
			}
		},
		func() { r.How, r.Questions, r.Changes.Overview = nil, nil, "" },
	}

	for _, step := range steps {
		if size(r) <= maxBytes {
			break
		}
		step()
	}

	if size(r) <= maxBytes {
		return r
	}

	flagged := r.Changes.Files
	r.Changes.Files = nil
	if size(r) > maxBytes {
		r.Attention.Signals = withoutPaths(r.Attention.Signals)
	}
	r.Changes.Files = mostFiles(r, flagged, maxBytes)

	return r
}

func mostFiles(r Report, files []File, maxBytes int) []File {
	n := sort.Search(len(files)+1, func(n int) bool {
		r.Changes.Files = topFiles(files, n)
		return size(r) > maxBytes
	})

	return topFiles(files, max(n-1, 0))
}

func withoutPaths(signals []Signal) []Signal {
	out := slices.Clone(signals)
	for i := range out {
		out[i].Paths = nil
	}

	return out
}

func topFiles(files []File, n int) []File {
	if len(files) <= n {
		return files
	}

	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}

	sort.SliceStable(order, func(i, j int) bool {
		a, b := files[order[i]], files[order[j]]
		if fa, fb := len(a.Flags) > 0, len(b.Flags) > 0; fa != fb {
			return fa
		}

		return a.Added+a.Removed > b.Added+b.Removed
	})

	keep := order[:n]
	slices.Sort(keep)

	out := make([]File, n)
	for i, idx := range keep {
		out[i] = files[idx]
	}

	return out
}

func size(r Report) int {
	b, err := json.Marshal(r)
	if err != nil {
		return 0
	}

	return len(b)
}
