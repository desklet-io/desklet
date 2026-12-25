package gitops

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestGit_KeepBranch(t *testing.T) {
	t.Parallel()
	const branch = "desklet/work-1"
	tests := []struct {
		name      string
		agent     func(t *testing.T, cp, start, delivered string)
		wantTip   func(start, delivered string) string
		wantMoved bool
		detached  bool
	}{
		{name: "a branch at the delivery commit is left alone",
			agent:   func(t *testing.T, cp, _, delivered string) { gittest.Run(t, cp, "reset", "-q", delivered) },
			wantTip: func(_, delivered string) string { return delivered }},
		{name: "a deleted task branch comes back",
			agent: func(t *testing.T, cp, _, _ string) {
				gittest.Run(t, cp, "checkout", "-q", "--detach")
				gittest.Run(t, cp, "branch", "-q", "-D", branch)
			},
			wantTip: func(start, _ string) string { return start }, wantMoved: true, detached: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := gittest.Repo(t, true)
			start := gittest.Run(t, repo, "rev-parse", "HEAD")
			delivered := gittest.Commit(t, repo, "delivered")
			gittest.Run(t, repo, "reset", "-q", "--hard", start)
			cp := filepath.Join(t.TempDir(), "copy")
			gittest.Run(t, repo, "worktree", "add", "-q", "-b", branch, cp, start)

			tt.agent(t, cp, start, delivered)
			kept, err := New(Opts{}).KeepBranch(t.Context(), KeepBranch{Repo: repo, Copy: cp, Branch: branch,
				Tips: []string{start, delivered}})
			require.NoError(t, err)

			want := tt.wantTip(start, delivered)
			assert.Equal(t, want, kept.Tip)
			assert.Equal(t, tt.wantMoved, kept.Moved)
			assert.Equal(t, tt.detached, kept.Detached)
			assert.Equal(t, want, gittest.Run(t, repo, "rev-parse", "refs/heads/"+branch))
			assert.Equal(t, "refs/heads/"+branch, gittest.Run(t, cp, "symbolic-ref", "HEAD"))
			assert.Empty(t, gittest.Run(t, cp, "status", "--porcelain"), "the index follows the kept tip")
		})
	}
}
