package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestRunner_copyFiles(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	gittest.Write(t, h.repo, map[string]string{
		".gitignore": "node_modules/\n.env.test\n.npmrc\n",
		".desklet/copy.toml": "link = [\"node_modules\"]\n" +
			"copy = [\".env.test\", \".npmrc\", \"README.md\", \"../outside.txt\"]\n",
	})
	gittest.Commit(t, h.repo, "copy rules")
	gittest.Write(t, h.repo, map[string]string{
		"node_modules/pkg/index.js": "code\n",
		".env.test":                 "DB=test\n",
		".npmrc":                    "//registry/:_authToken=secret\n",
	})
	fr := recordAtFinish(t, h)

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_deps", Title: "Deps",
		Instruction: "#fake write app.txt x\n#fake say done"}}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, []fakedesklet.RunFile{{Path: "app.txt", Status: "added", LinesAdded: 1}}, v.Files,
		"the link and the copied file are not the agent's changes")
	status := eventTexts(t, v, "status")
	assert.Contains(t, status, "Left .npmrc out of the copy: "+reasonCredentials)
	assert.Contains(t, status, "Left README.md out of the copy: "+reasonNotIgnored)
	assert.Contains(t, status, "Left ../outside.txt out of the copy: "+reasonNotLocal)

	rec, _ := fr.get(t)
	target, err := os.Readlink(filepath.Join(rec.Worktree, "node_modules"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(h.repo, "node_modules"), target)
	env, err := os.ReadFile(filepath.Join(rec.Worktree, ".env.test"))
	require.NoError(t, err)
	assert.Equal(t, "DB=test\n", string(env))
	assert.NoFileExists(t, filepath.Join(rec.Worktree, ".npmrc"))
	assert.Equal(t, []string{"node_modules"}, r.linked)
	assert.Contains(t, r.copyPrompt(), "read-only links to the person's folder: node_modules")
}

func TestPlaceCopyFiles_reusedCopy(t *testing.T) {
	t.Parallel()

	repo := gittest.Repo(t, true)
	gittest.Write(t, repo, map[string]string{".gitignore": "node_modules/\n.env.test\nvendor/\n"})
	gittest.Commit(t, repo, "ignore")
	gittest.Write(t, repo, map[string]string{"node_modules/a.js": "a\n", ".env.test": "person\n", "vendor/b.js": "b\n"})
	cp := filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
	require.NoError(t, os.MkdirAll(cp, 0o755))
	rules := copyRules{Link: []string{"node_modules", "vendor"}, Copy: []string{".env.test"}}

	links, refused := placeCopyFiles(t.Context(), cp, rules)
	require.Empty(t, refused)
	require.Equal(t, []string{"node_modules", "vendor"}, links)

	require.NoError(t, os.WriteFile(filepath.Join(cp, ".env.test"), []byte("agent\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(cp, "vendor")))
	require.NoError(t, os.Mkdir(filepath.Join(cp, "vendor"), 0o755))

	links, refused = placeCopyFiles(t.Context(), cp, rules)
	assert.Empty(t, refused)
	assert.Equal(t, []string{"node_modules"}, links, "a link the agent replaced with its own folder stays replaced")
	env, err := os.ReadFile(filepath.Join(cp, ".env.test"))
	require.NoError(t, err)
	assert.Equal(t, "agent\n", string(env), "a reused copy keeps the agent's edit")
}

func TestPlaceCopyFiles_refusals(t *testing.T) {
	t.Parallel()

	repo := gittest.Repo(t, true)
	outside := t.TempDir()
	gittest.Write(t, repo, map[string]string{".gitignore": "*.local\nnode_modules/\nlinked\nbig.bin\n.envrc\n"})
	gittest.Commit(t, repo, "ignore")
	gittest.Write(t, repo, map[string]string{"a.local": "a\n", "node_modules/x": "x\n", ".envrc": "export A=1\n",
		"sub/a.local": "a\n"})
	require.NoError(t, os.Symlink(outside, filepath.Join(repo, "linked")))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "big.bin"), make([]byte, maxCopyBytes+1), 0o600))
	cp := filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
	require.NoError(t, os.MkdirAll(cp, 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(cp, "sub")))

	many := make([]string, maxCopyEntries+1)
	for i := range many {
		many[i] = "a.local"
	}
	tests := []struct {
		name  string
		rules copyRules
		want  string
	}{
		{"an absolute path", copyRules{Copy: []string{"/etc/hosts"}}, reasonNotLocal},
		{"a reserved name", copyRules{Link: []string{".git"}}, reasonReserved},
		{"a file that runs code", copyRules{Copy: []string{".envrc"}}, reasonRunsCode},
		{"a key file", copyRules{Copy: []string{"deploy.pem"}}, reasonCredentials},
		{"a credential file in another case, the same file on macOS", copyRules{Copy: []string{".PYPIRC"}},
			reasonCredentials},
		{"a link in the folder", copyRules{Link: []string{"linked"}}, reasonThroughLink},
		{"a link the agent left in the copy", copyRules{Copy: []string{"sub/a.local"}}, reasonThroughLink},
		{"a file named as a link", copyRules{Copy: []string{"node_modules"}}, reasonNotFile},
		{"a missing path", copyRules{Copy: []string{"b.local"}}, reasonMissing},
		{"over the size limit", copyRules{Copy: []string{"big.bin"}}, reasonTooLarge},
		{"over the entry limit", copyRules{Copy: many}, reasonTooMany},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, refused := placeCopyFiles(t.Context(), cp, tt.rules)
			require.NotEmpty(t, refused)
			assert.Equal(t, tt.want, refused[len(refused)-1].reason)
		})
	}
	assert.NoFileExists(t, filepath.Join(outside, "a.local"), "nothing is written through the agent's link")
}

func TestRunner_prepareCopyLeftover(t *testing.T) {
	t.Parallel()

	boot := startLeftover(t, t.TempDir(), false).Boot
	if boot == "" {
		t.Skip("no boot id on this platform")
	}
	h := newHarness(t)
	cp := t.TempDir()
	base := changes.Commit{Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tree: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	require.NoError(t, h.dir.SaveWorktree("tsk_1", hoststate.Worktree{Folder: h.repo, Path: cp, Branch: "desklet/tsk_1",
		Base: base, LeftoverBoot: boot}))
	r := &runner{opts: h.opts, start: hostapi.Start{Task: hostapi.Task{ID: "tsk_1"}}}

	assert.Equal(t, []string{textCopyLeftover}, r.prepareCopy(t.Context(), cp, base.Tree, t.TempDir()))
	entries, err := os.ReadDir(cp)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is written into a copy a leftover program may still use")
}
