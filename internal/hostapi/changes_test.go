package hostapi

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChangesReq_Fit(t *testing.T) {
	t.Parallel()

	t.Run("within the caps it is unchanged", func(t *testing.T) {
		req := ChangesReq{Files: []ChangedFile{{Path: "a.go", Status: "added", LinesAdded: 1}},
			Signals: []Signal{{Kind: "large_change", Level: "careful", Detail: "Changes 900 lines (more than 400)"}}}
		assert.Equal(t, req, req.Fit(MaxChangesBody))
	})

	t.Run("more files than the server lists", func(t *testing.T) {
		files := make([]ChangedFile, MaxChangedFiles+1)
		for i := range files {
			files[i] = ChangedFile{Path: fmt.Sprintf("f%d", i), Status: "added", LinesAdded: i}
		}

		got := ChangesReq{Files: files}.Fit(MaxChangesBody)
		require.Len(t, got.Files, MaxChangedFiles)
		assert.Equal(t, "f1", got.Files[0].Path, "the smallest change is the one left out")
		assert.Equal(t, []Signal{{Kind: "large_change", Level: "careful",
			Detail: "5001 files changed; the first 5000 are listed"}}, got.Signals)
	})

	t.Run("5000 long paths fit in 2 MiB, flagged and largest first", func(t *testing.T) {
		long := strings.Repeat("d/", 450)
		files := make([]ChangedFile, MaxChangedFiles)
		for i := range files {
			files[i] = ChangedFile{Path: fmt.Sprintf("%s%04d.go", long, i), Status: "modified", LinesAdded: i}
		}
		files[0].Flags = []string{"critical_path"}
		files[1].Flags = []string{"secrets_risk"}

		req := ChangesReq{BaseRevision: "abc", Files: files,
			Signals: []Signal{{Kind: "large_change", Level: "careful", Detail: "Changes 9000 lines (more than 400)"}}}
		got := req.Fit(MaxChangesBody)

		body, err := Marshal(got)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(body), MaxChangesBody)
		assert.Greater(t, len(body), MaxChangesBody-2000, "the budget is used, not wasted")

		k := len(got.Files)
		require.Greater(t, k, 2)
		require.Less(t, k, MaxChangedFiles)
		assert.Equal(t, files[0].Path, got.Files[0].Path)
		assert.Equal(t, files[1].Path, got.Files[1].Path)
		assert.Equal(t, files[MaxChangedFiles-k+2].Path, got.Files[2].Path, "then the largest, in their own order")
		assert.Equal(t, files[MaxChangedFiles-1].Path, got.Files[k-1].Path)
		assert.True(t, slices.IsSortedFunc(got.Files[2:], func(a, b ChangedFile) int { return a.LinesAdded - b.LinesAdded }))

		assert.Equal(t, fmt.Sprintf("Changes 9000 lines (more than 400); 5000 files changed; the first %d are listed", k),
			got.Signals[0].Detail)
		assert.Equal(t, "Changes 9000 lines (more than 400)", req.Signals[0].Detail, "the caller's slice is left alone")
		assert.Len(t, req.Files, MaxChangedFiles)
	})
}
