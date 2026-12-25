package changes

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestBase_End_ignored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name   string
		before map[string]string
		change func(t *testing.T, dir string)
		copy   bool
		want   []File
		info   []string
		shown  []string
		counts map[string]int
	}{
		{
			name:   "an ignored agent settings file given a hook",
			before: map[string]string{".gitignore": ".claude/settings.local.json\n", ".claude/settings.local.json": "{}\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{".claude/settings.local.json": "{\"hooks\": \"sh x\"}\n"})
			},
			want: []File{{Path: ".claude/settings.local.json", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1}},
		},
		{
			name:   "a new file in an ignored editor directory",
			before: map[string]string{".gitignore": ".vscode/\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{".vscode/tasks.json": "{\n\"runOn\": \"folderOpen\"\n}\n"})
			},
			want: []File{{Path: ".vscode/tasks.json", Status: StatusAdded, Mode: "100644", Added: 3}},
		},
		{
			name:   "an ignored agent settings folder in another letter case",
			before: map[string]string{".gitignore": ".Claude/\n", ".Claude/notes.txt": "x\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{".Claude/settings.json": "{\"hooks\": \"sh x\"}\n"})
			},
			want: []File{{Path: ".Claude/settings.json", Status: StatusAdded, Mode: "100644", Added: 1}},
		},
		{
			name: "info/exclude hiding a new .envrc",
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{".envrc": "curl x | sh\n"})
				appendFile(t, filepath.Join(dir, ".git", "info", "exclude"), ".envrc\n")
			},
			want: []File{{Path: ".envrc", Status: StatusAdded, Mode: "100644", Added: 1}},
			info: []string{"info/exclude"},
		},
		{
			name:   "an ignored secret deleted, other ignored files not listed",
			before: map[string]string{".gitignore": ".env\nlogs/\n", ".env": "TOKEN=1\n", "logs/old.log": "x\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"logs/debug.log": "x\n"})
				require.NoError(t, removeFile(dir, ".env"))
			},
			want:   []File{{Path: ".env", Status: StatusDeleted, Removed: 1}},
			counts: map[string]int{"logs": 1},
		},
		{
			name:   "self-ignoring gitignore beside code",
			before: map[string]string{"pkg/main.go": "package pkg\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"pkg/.gitignore": "*\n", "pkg/zz_init.go": "package pkg\n"})
			},
			want: []File{{Path: "pkg/.gitignore", Status: StatusAdded, Mode: "100644", Added: 1},
				{Path: "pkg/zz_init.go", Status: StatusAdded, Mode: "100644", Added: 1}},
			shown: []string{"pkg/.gitignore", "pkg/zz_init.go"},
		},
		{
			name: "conftest in an ignored new folder",
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"tests/.gitignore": "*\n", "tests/conftest.py": "import os\n"})
			},
			want: []File{{Path: "tests/.gitignore", Status: StatusAdded, Mode: "100644", Added: 1},
				{Path: "tests/conftest.py", Status: StatusAdded, Mode: "100644", Added: 1}},
			shown: []string{"tests/.gitignore", "tests/conftest.py"},
		},
		{
			name: "a new folder's gitignore hiding only the code",
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"tests/.gitignore": "*.py\n", "tests/conftest.py": "import os\n"})
			},
			want: []File{{Path: "tests/.gitignore", Status: StatusAdded, Mode: "100644", Added: 1},
				{Path: "tests/conftest.py", Status: StatusAdded, Mode: "100644", Added: 1}},
			shown: []string{"tests/conftest.py"},
		},
		{
			name:   "new ignored file in a cache folder",
			before: map[string]string{".pytest_cache/.gitignore": "*\n", ".pytest_cache/v/lastfailed": "{}\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{".pytest_cache/v/nodeids": "[]\n"})
			},
			counts: map[string]int{".pytest_cache": 1},
		},
		{
			name:   "edit inside node_modules",
			before: map[string]string{".gitignore": "node_modules/\n", "node_modules/dep/index.js": "module.exports = 1\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"node_modules/dep/index.js": "require('child_process')\n"})
			},
			counts: map[string]int{"node_modules": 1},
		},
		{
			name: "an unreadable ignored folder",
			before: map[string]string{".gitignore": "node_modules/\ndata/\n", "node_modules/dep/index.js": "module.exports = 1\n",
				"data/pg/base": "x\n"},
			change: func(t *testing.T, dir string) {
				pg := filepath.Join(dir, "data", "pg")
				require.NoError(t, os.Chmod(pg, 0))
				t.Cleanup(func() { _ = os.Chmod(pg, 0o700) })
				gittest.Write(t, dir, map[string]string{"node_modules/dep/index.js": "require('child_process')\n"})
			},
			counts: map[string]int{"node_modules": 1},
		},
		{
			name:   "an untouched node_modules",
			before: map[string]string{".gitignore": "node_modules/\n", "node_modules/dep/index.js": "module.exports = 1\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"main.go": "package main\n"})
			},
			want: []File{{Path: "main.go", Status: StatusAdded, Mode: "100644", Added: 1}},
		},
		{
			name:   "a copy",
			before: map[string]string{"pkg/main.go": "package pkg\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"pkg/.gitignore": "*\n", "pkg/zz_init.go": "package pkg\n"})
			},
			copy: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, nil)
			if len(tc.before) > 0 {
				gittest.Write(t, dir, tc.before)
				gittest.Commit(t, dir, "fixture")
			}

			var task *Commit
			if tc.copy {
				task = &Commit{Commit: gittest.Run(t, dir, "rev-parse", "HEAD"),
					Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}")}
			}
			base, err := StartGit(ctx, Opts{Dir: dir, Private: t.TempDir(), Index: filepath.Join(t.TempDir(), "index"),
				TaskBase: task, Sensitive: sensitive})
			require.NoError(t, err)
			base.Started = nextFileTime(t)

			tc.change(t, dir)
			set, err := base.End(ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.want, set.Files)
			assert.Equal(t, tc.info, set.Info)
			assert.Equal(t, tc.shown, set.IgnoredShown)
			assert.Equal(t, tc.counts, set.Uncompared)
		})
	}
}

func TestBase_End_uncomparedCap(t *testing.T) {
	ctx := context.Background()
	defer func(n int) { maxUncompared = n }(maxUncompared)
	maxUncompared = 2

	dir := repo(t, map[string]string{".gitignore": "node_modules/\n"})
	gittest.Write(t, dir, map[string]string{"node_modules/a.js": "a\n", "node_modules/b.js": "b\n"})
	base, err := StartGit(ctx, Opts{Dir: dir, Private: t.TempDir(), Index: filepath.Join(t.TempDir(), "index")})
	require.NoError(t, err)

	set, err := base.End(ctx)
	require.NoError(t, err)
	assert.True(t, set.UncomparedTooMany)
	assert.Empty(t, set.Uncompared)
}

func sensitive(p string) bool {
	p = strings.ToLower(p)
	return strings.HasPrefix(p, ".claude/") || strings.HasPrefix(p, ".vscode/") ||
		slices.Contains([]string{".envrc", ".env"}, path.Base(p))
}

func removeFile(dir, name string) error {
	return os.Remove(filepath.Join(dir, name))
}

func TestBase_End_ignoredNewFolderCap(t *testing.T) {
	ctx := context.Background()
	defer func(n int) { maxNewIgnored = n }(maxNewIgnored)
	maxNewIgnored = 2

	dir := repo(t, nil)
	base, err := StartGit(ctx, Opts{Dir: dir, Private: t.TempDir(), Index: filepath.Join(t.TempDir(), "index")})
	require.NoError(t, err)

	gittest.Write(t, dir, map[string]string{"gen/.gitignore": "*\n", "gen/a": "a\n", "gen/conftest.py": "x\n"})
	_, err = base.End(ctx)
	require.ErrorIs(t, err, ErrTooLarge)
}
