package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestChangedRefs(t *testing.T) {
	before := Refs{"refs/heads/master": "a", "refs/heads/own": "a", "refs/tags/v1": "a", HeadRef: "-> refs/heads/own"}
	tests := []struct {
		name  string
		after Refs
		want  []string
	}{
		{name: "unchanged", after: Refs{"refs/heads/master": "a", "refs/heads/own": "a", "refs/tags/v1": "a",
			HeadRef: "-> refs/heads/own"}},
		{name: "own branch moved is skipped", after: Refs{"refs/heads/master": "a", "refs/heads/own": "b",
			"refs/tags/v1": "a", HeadRef: "-> refs/heads/own"}},
		{name: "added ref", after: Refs{"refs/heads/master": "a", "refs/heads/own": "a", "refs/tags/v1": "a",
			"refs/replace/x": "b", HeadRef: "-> refs/heads/own"}, want: []string{"refs/replace/x"}},
		{name: "deleted ref", after: Refs{"refs/heads/master": "a", "refs/heads/own": "a",
			HeadRef: "-> refs/heads/own"}, want: []string{"refs/tags/v1"}},
		{name: "moved branch and switched HEAD", after: Refs{"refs/heads/master": "b", "refs/heads/own": "a",
			"refs/tags/v1": "a", HeadRef: "-> refs/heads/master"}, want: []string{HeadRef, "refs/heads/master"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ChangedRefs(before, tc.after, map[string]bool{"refs/heads/own": true}))
		})
	}
}

func TestSnapshotRefs(t *testing.T) {
	repo := gittest.Repo(t, true)
	gitDir := filepath.Join(repo, ".git")
	blob := gittest.Run(t, repo, "rev-parse", "HEAD:README.md")
	gittest.Run(t, repo, "tag", "v1")
	gittest.Run(t, repo, "branch", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("stashed\n"), 0o600))
	gittest.Run(t, repo, "stash", "-q")
	gittest.Run(t, repo, "update-ref", "refs/replace/"+blob, "HEAD")
	head := gittest.Run(t, repo, "rev-parse", "HEAD")

	t.Run("all refs and HEAD's target", func(t *testing.T) {
		t.Setenv("GIT_DIR", t.TempDir())
		refs, err := SnapshotRefs(t.Context(), gitDir)
		require.NoError(t, err)

		for _, name := range []string{"refs/heads/feature", "refs/tags/v1", "refs/replace/" + blob, "refs/stash"} {
			assert.Contains(t, refs, name)
		}
		assert.Equal(t, head, refs["refs/heads/master"])
		assert.Equal(t, "-> refs/heads/master", refs[HeadRef])
		assert.Equal(t, "refs/heads/master", HeadBranch(refs))
	})

	gittest.Run(t, repo, "checkout", "-q", "--detach")
	refs, err := SnapshotRefs(t.Context(), gitDir)
	require.NoError(t, err)
	assert.Equal(t, head, refs[HeadRef])
	assert.Empty(t, HeadBranch(refs), "a detached HEAD names no branch")
}

func TestGitCommand(t *testing.T) {
	t.Setenv("GIT_DIR", "/elsewhere")
	t.Setenv("GIT_WORK_TREE", "/elsewhere")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)

	cmd := GitCommand(t.Context(), "status")
	assert.Equal(t, []string{"git", "--no-pager"}, cmd.Args[:2])
	assert.Subset(t, cmd.Args, []string{"core.hooksPath=" + os.DevNull, "core.fsmonitor=false"})
	assert.Equal(t, "status", cmd.Args[len(cmd.Args)-1])

	tests := []struct {
		name string
		kv   string
		want bool
	}{
		{name: "repository redirect dropped", kv: "GIT_DIR=/elsewhere"},
		{name: "work tree redirect dropped", kv: "GIT_WORK_TREE=/elsewhere"},
		{name: "person's global config kept", kv: "GIT_CONFIG_GLOBAL=" + os.DevNull, want: true},
		{name: "replace refs ignored", kv: "GIT_NO_REPLACE_OBJECTS=1", want: true},
		{name: "no optional locks", kv: "GIT_OPTIONAL_LOCKS=0", want: true},
		{name: "no prompts", kv: "GIT_TERMINAL_PROMPT=0", want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, slices.Contains(cmd.Env, tc.kv))
		})
	}
}
