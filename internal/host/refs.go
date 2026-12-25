package host

import (
	"path/filepath"
	"slices"
	"sync"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const refDeleted = ""

type hostWrite struct {
	sha string
	// end is zero while the write is under way
	end uint64
}

// hostRefs holds the last value the host itself wrote to each ref, so a run's ref check never blames an agent for it
type hostRefs struct {
	mu    sync.Mutex
	gen   uint64
	repos map[string]map[string][]*hostWrite
}

func newHostRefs() *hostRefs {
	return &hostRefs{repos: map[string]map[string][]*hostWrite{}}
}

func gitDirOf(folder string) string {
	return filepath.Join(folders.ResolveLoose(folder), ".git")
}

func (h *hostRefs) now() uint64 {
	if h == nil {
		return 0
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gen
}

// wrote registers a write before it runs; the answered done keeps it on success, dropping the finished writes
// registered before it, and drops only this write on failure
func (h *hostRefs) wrote(folder, ref, sha string) (done func(ok bool)) {
	if h == nil {
		return func(bool) {}
	}

	key := gitDirOf(folder)

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.repos[key] == nil {
		h.repos[key] = map[string][]*hostWrite{}
	}
	w := &hostWrite{sha: sha}
	h.repos[key][ref] = append(h.repos[key][ref], w)

	return func(ok bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if ok {
			h.gen++
			w.end = h.gen
		}
		list := h.repos[key][ref]
		i := slices.Index(list, w)
		var kept []*hostWrite
		for j, o := range list {
			if j == i && ok || j > i || j < i && (!ok || o.end == 0) {
				kept = append(kept, o)
			}
		}
		h.repos[key][ref] = kept
		if len(h.repos[key][ref]) == 0 {
			delete(h.repos[key], ref)
		}
	}
}

// foreign keeps the changed refs that no host write under way or finished after since explains
func (h *hostRefs) foreign(gitDir string, since uint64, changed []string, after sandbox.Refs) []string {
	if h == nil || len(changed) == 0 {
		return changed
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	written := h.repos[filepath.Clean(gitDir)]
	var out []string
	for _, ref := range changed {
		explained := slices.ContainsFunc(written[ref], func(w *hostWrite) bool {
			return (w.end == 0 || w.end > since) && after[ref] == w.sha
		})
		if !explained {
			out = append(out, ref)
		}
	}
	return out
}
