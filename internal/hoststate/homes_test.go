package hoststate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_TaskHome(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	base := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
	home, err := d.TaskHome(base, "run_1", "boot1")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(d.Root(), "homes", "rt1", "owner", "agt_a", "tsk_1"), home)

	_, err = d.TaskHome(base, "run_2", "")
	require.Error(t, err, "a home is never handed out without the run's mark")

	others := []HomeKey{
		{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeShared},
		{Runtime: "rt1", Agent: "agt_b", Task: "tsk_1", Class: HomeOwner},
		{Runtime: "rt1", Agent: "agt_a", Task: "tsk_2", Class: HomeOwner},
	}
	for _, k := range others {
		p, err := d.TaskHome(k, "run_1", "boot1")
		require.NoError(t, err)
		assert.NotEqual(t, home, p, k)
	}

	var rec HomeRecord
	require.NoError(t, readJSON(home+".json", &rec))
	assert.WithinDuration(t, time.Now(), rec.UsedAt, time.Minute)
	assert.Equal(t, map[string]string{"run_1": "boot1"}, rec.Busy)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(home)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		info, err = os.Stat(home + ".json")
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	bad := []HomeKey{
		{Runtime: "../x", Agent: "a", Task: "t", Class: HomeOwner},
		{Runtime: "r", Agent: "a/b", Task: "t", Class: HomeOwner},
		{Runtime: "r", Agent: "a", Task: "..", Class: HomeOwner},
		{Runtime: "r", Agent: "a", Task: "t", Class: "guest"},
	}
	for _, k := range bad {
		t.Run(fmt.Sprintf("%+v", k), func(t *testing.T) {
			_, err := d.TaskHome(k, "run_1", "boot1")
			require.Error(t, err)
		})
	}
}

func TestDir_AddHomeSession(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
	home, err := d.TaskHome(k, "run_1", "boot1")
	require.NoError(t, err)

	for i := range homeSessionsKeep + 1 {
		require.NoError(t, d.AddHomeSession(k, fmt.Sprintf("s%d", i), "key"))
	}
	require.NoError(t, d.AddHomeSession(k, "s20", "chatgpt"))

	var rec HomeRecord
	require.NoError(t, readJSON(home+".json", &rec))
	require.Len(t, rec.Sessions, homeSessionsKeep)
	assert.Equal(t, "s1", rec.Sessions[0], "the oldest sessions fall off")
	assert.Equal(t, "s20", rec.Sessions[homeSessionsKeep-1], "a repeated session moves to the end once")
	assert.NotContains(t, rec.Sessions[:homeSessionsKeep-1], "s20")
	assert.Len(t, rec.Ways, homeSessionsKeep, "a fallen-off session takes its way along")

	way, known, err := d.HomeSessionWay(k, "s20")
	require.NoError(t, err)
	assert.True(t, known)
	assert.Equal(t, "key", way, "an ask reopening a session on another way keeps the way it started on")
}

func TestDir_ReleaseHome(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
	home, err := d.TaskHome(k, "run_1", "boot1")
	require.NoError(t, err)
	_, err = d.TaskHome(k, "run_2", "boot1")
	require.NoError(t, err)

	require.NoError(t, d.ReleaseHome(k, "run_1"))

	var rec HomeRecord
	require.NoError(t, readJSON(home+".json", &rec))
	assert.Equal(t, map[string]string{"run_2": "boot1"}, rec.Busy, "a run frees only its own mark")

	other := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeShared}
	require.NoError(t, d.ReleaseHome(other, "run_1"))
	otherHome, err := d.homePath(other)
	require.NoError(t, err)
	assert.False(t, exists(otherHome+".json"), "freeing a home never made writes no record")
}

func TestDir_FindHomeSession(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	owner := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
	shared := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeShared}
	require.NoError(t, d.AddHomeSession(owner, "s-owner", "key"))
	require.NoError(t, d.AddHomeSession(shared, "s-guest", "key"))

	tests := []struct {
		name    string
		session string
		want    HomeKey
		found   bool
	}{
		{name: "owner session", session: "s-owner", want: owner, found: true},
		{name: "shared session", session: "s-guest", want: shared, found: true},
		{name: "unknown session", session: "s-other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, found, err := d.FindHomeSession("rt1", "agt_a", "tsk_1", tt.session)
			require.NoError(t, err)
			assert.Equal(t, tt.found, found)
			assert.Equal(t, tt.want, k)
		})
	}

	_, found, err := d.FindHomeSession("rt1", "agt_b", "tsk_1", "s-owner")
	require.NoError(t, err)
	assert.False(t, found, "another agent's home never answers")
}

func TestDir_PruneHomes(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	home := func(task string, usedAt time.Time) string {
		k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: task, Class: HomeOwner}
		p, err := d.TaskHome(k, "run_1", "boot1")
		require.NoError(t, err)
		require.NoError(t, writeJSON(p+".json", HomeRecord{UsedAt: usedAt}))
		return p
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	old := home("old", cutoff.Add(-time.Hour))
	recent := home("recent", cutoff.Add(time.Hour))
	busy := home("busy", cutoff.Add(-time.Hour))
	orphan := filepath.Join(d.Root(), "homes", "rt1", "shared", "agt_a", "orphan")
	require.NoError(t, os.MkdirAll(orphan, 0o700))
	broken := home("broken", cutoff.Add(time.Hour))
	require.NoError(t, os.WriteFile(broken+".json", []byte("{"), 0o600))

	err = d.PruneHomes(cutoff, 1<<30, func(p string) bool { return p == busy }, noBoot)
	require.ErrorContains(t, err, "broken", "an unreadable record is reported")

	tests := []struct {
		name string
		path string
		kept bool
	}{
		{name: "old", path: old},
		{name: "recent", path: recent, kept: true},
		{name: "in use", path: busy, kept: true},
		{name: "no record", path: orphan},
		{name: "unreadable record may hide a busy mark", path: broken, kept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.kept, exists(tt.path))
			if tt.path != orphan {
				assert.Equal(t, tt.kept, exists(tt.path+".json"))
			}
		})
	}
}

func TestDir_PruneHomes_sizeCap(t *testing.T) {
	t.Parallel()

	now := time.Now()
	home := func(t *testing.T, d *Dir, task string, age time.Duration, files map[string]int) string {
		k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: task, Class: HomeShared}
		p, err := d.TaskHome(k, "run_1", "boot1")
		require.NoError(t, err)
		for name, size := range files {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(p, name)), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(p, name), make([]byte, size), 0o600))
		}
		require.NoError(t, writeJSON(p+".json", HomeRecord{UsedAt: now.Add(-age)}))
		return p
	}

	t.Run("the least recently used go, measured after the caches", func(t *testing.T) {
		d, err := Open(t.TempDir())
		require.NoError(t, err)
		data := map[string]int{"projects/s.jsonl": 100, ".npm/cache": 1000}
		busy := home(t, d, "busy", 4*time.Hour, map[string]int{"projects/s.jsonl": 100})
		oldest := home(t, d, "oldest", 3*time.Hour, data)
		older := home(t, d, "older", 2*time.Hour, data)
		newest := home(t, d, "newest", time.Hour, data)

		require.NoError(t, d.PruneHomes(now.Add(-24*time.Hour), 250, func(p string) bool { return p == busy }, noBoot))

		assert.True(t, exists(busy), "a home in use stays and still counts")
		assert.False(t, exists(oldest))
		assert.False(t, exists(oldest+".json"))
		assert.False(t, exists(older))
		assert.True(t, exists(filepath.Join(newest, "projects", "s.jsonl")))
		assert.False(t, exists(filepath.Join(newest, ".npm")))
	})
}

func TestDir_PruneHomes_busy(t *testing.T) {
	t.Parallel()

	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	thisBoot := func(b string) bool { return b == "now" }

	tests := []struct {
		name    string
		inUse   bool
		busy    map[string]string
		stale   bool
		kept    bool
		cleared bool
	}{
		{name: "in use", inUse: true, stale: true, kept: true},
		{name: "a run of this boot", busy: map[string]string{"run_1": "now"}, stale: true, kept: true},
		{name: "a run of another boot, stale", busy: map[string]string{"run_1": "before"}, stale: true},
		{name: "a run of another boot", busy: map[string]string{"run_1": "before"}, kept: true, cleared: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d, err := Open(t.TempDir())
			require.NoError(t, err)
			k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
			home, err := d.homePath(k)
			require.NoError(t, err)
			writeFiles(t, home, []string{"sessions/s.json", ".npm/_cacache/x"})
			usedAt := time.Now()
			if tt.stale {
				usedAt = cutoff.Add(-time.Hour)
			}
			require.NoError(t, writeJSON(home+".json", HomeRecord{Busy: tt.busy, UsedAt: usedAt}))

			require.NoError(t, d.PruneHomes(cutoff, 1<<30, func(string) bool { return tt.inUse }, thisBoot))

			assert.Equal(t, tt.kept, exists(filepath.Join(home, "sessions", "s.json")))
			assert.Equal(t, tt.kept && !tt.cleared, exists(filepath.Join(home, ".npm")))
		})
	}
}

func TestDir_PruneHomes_failingHome(t *testing.T) {
	t.Parallel()

	skipWithoutModes(t)
	d, err := Open(t.TempDir())
	require.NoError(t, err)
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	stale := func(agent string) string {
		p, err := d.TaskHome(HomeKey{Runtime: "rt1", Agent: agent, Task: "tsk_1", Class: HomeOwner}, "run_1", "boot1")
		require.NoError(t, err)
		require.NoError(t, writeJSON(p+".json", HomeRecord{UsedAt: cutoff.Add(-time.Hour)}))
		return p
	}
	stuck := stale("agt_a")
	next := stale("agt_b")
	require.NoError(t, os.Chmod(filepath.Dir(stuck), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(stuck), 0o700) })

	err = d.PruneHomes(cutoff, 1<<30, func(string) bool { return false }, noBoot)

	require.Error(t, err)
	assert.True(t, exists(stuck))
	assert.False(t, exists(next), "one home that cannot go does not keep the others")
}

func TestDir_PruneHomes_readOnlyTree(t *testing.T) {
	t.Parallel()

	skipWithoutModes(t)
	d, err := Open(t.TempDir())
	require.NoError(t, err)
	k := HomeKey{Runtime: "rt1", Agent: "agt_a", Task: "tsk_1", Class: HomeOwner}
	home, err := d.TaskHome(k, "run_1", "boot1")
	require.NoError(t, err)
	readOnlyModCache(t, home)
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	require.NoError(t, writeJSON(home+".json", HomeRecord{UsedAt: cutoff.Add(-time.Hour)}))

	require.NoError(t, d.PruneHomes(cutoff, 1<<30, func(string) bool { return false }, noBoot))

	assert.False(t, exists(home))
	assert.False(t, exists(home+".json"))
}

func TestClearHomeCaches(t *testing.T) {
	t.Parallel()

	resume := []string{"projects/p/s.jsonl", "sessions/s.json", ".claude.json", "settings.json", ".bun/bin/bun",
		"go/bin/tool", "Library/Application Support/x", ".npmrc"}
	caches := []string{"Library/Caches/go-build/aa/x", ".cache/x", ".npm/_cacache/x", ".bun/install/cache/x",
		"go/pkg/mod/cache/download/x"}

	tests := []struct {
		name    string
		modes   bool
		setup   func(t *testing.T, home, outside string)
		wantErr bool
		check   func(t *testing.T, home, outside string)
	}{
		{name: "every cache goes, resume files stay", setup: func(t *testing.T, home, _ string) {
			writeFiles(t, home, append(caches, resume...))
		}, check: func(t *testing.T, home, _ string) {
			for _, c := range []string{"Library/Caches", ".cache", ".npm", ".bun/install/cache", "go/pkg/mod"} {
				assert.False(t, exists(filepath.Join(home, c)), c)
			}
			for _, r := range resume {
				assert.True(t, exists(filepath.Join(home, r)), r)
			}
		}},
		{name: "read-only module cache goes", modes: true, setup: func(t *testing.T, home, _ string) {
			readOnlyModCache(t, home)
		}, check: func(t *testing.T, home, _ string) {
			assert.False(t, exists(filepath.Join(home, "go", "pkg", "mod")))
		}},
		{name: "a link out of the home is not followed", modes: true, wantErr: true,
			setup: func(t *testing.T, home, outside string) {
				writeFiles(t, outside, []string{"Caches/keep", ".npm/keep"})
				require.NoError(t, os.Chmod(filepath.Join(outside, "Caches"), 0o555))
				require.NoError(t, os.Symlink(outside, filepath.Join(home, "Library")))
				require.NoError(t, os.Symlink(filepath.Join(outside, ".npm"), filepath.Join(home, ".npm")))
			}, check: func(t *testing.T, home, outside string) {
				assert.True(t, exists(filepath.Join(outside, "Caches", "keep")))
				assert.True(t, exists(filepath.Join(outside, ".npm", "keep")))
				info, err := os.Stat(filepath.Join(outside, "Caches"))
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o555), info.Mode().Perm(), "a folder outside keeps its mode")
				assert.False(t, exists(filepath.Join(home, ".npm")), "the link itself goes")
			}},
		{name: "a link inside a cache is removed, not followed", modes: true,
			setup: func(t *testing.T, home, outside string) {
				writeFiles(t, outside, []string{"keep"})
				require.NoError(t, os.Chmod(outside, 0o555))
				require.NoError(t, os.MkdirAll(filepath.Join(home, ".cache", "sub"), 0o700))
				require.NoError(t, os.Symlink(outside, filepath.Join(home, ".cache", "sub", "link")))
			}, check: func(t *testing.T, home, outside string) {
				assert.False(t, exists(filepath.Join(home, ".cache")))
				assert.True(t, exists(filepath.Join(outside, "keep")))
				info, err := os.Stat(outside)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o555), info.Mode().Perm(), "a folder outside keeps its mode")
			}},
		{name: "a hard-linked cache file leaves the file it links to", modes: true,
			setup: func(t *testing.T, home, outside string) {
				writeFiles(t, outside, []string{"keep"})
				require.NoError(t, os.Chmod(filepath.Join(outside, "keep"), 0o444))
				require.NoError(t, os.MkdirAll(filepath.Join(home, ".npm"), 0o700))
				require.NoError(t, os.Link(filepath.Join(outside, "keep"), filepath.Join(home, ".npm", "keep")))
			}, check: func(t *testing.T, home, outside string) {
				assert.False(t, exists(filepath.Join(home, ".npm")))
				data, err := os.ReadFile(filepath.Join(outside, "keep"))
				require.NoError(t, err)
				assert.Equal(t, "x", string(data))
				info, err := os.Stat(filepath.Join(outside, "keep"))
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o444), info.Mode().Perm())
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.modes {
				skipWithoutModes(t)
			}
			home, outside := t.TempDir(), t.TempDir()
			t.Cleanup(func() { makeTreeWritable(outside) })
			tt.setup(t, home, outside)

			err := clearHomeCaches(home)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			tt.check(t, home, outside)
		})
	}
}

func skipWithoutModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix modes and a non-root user")
	}
}

func readOnlyModCache(t *testing.T, home string) {
	t.Helper()
	mod := filepath.Join(home, "go", "pkg", "mod")
	writeFiles(t, mod, []string{"golang.org/x/text@v0.1.0/go.mod", "cache/download/x"})
	t.Cleanup(func() { makeTreeWritable(home) })
	for _, p := range []string{"golang.org/x/text@v0.1.0", "golang.org/x", "golang.org"} {
		require.NoError(t, os.Chmod(filepath.Join(mod, p), 0o555))
	}
}

func writeFiles(t *testing.T, dir string, names []string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	}
}

func makeTreeWritable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}

func TestDir_RemoveLegacyHomes(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	rt := filepath.Join(d.Root(), "runtimes", "x")
	require.NoError(t, os.MkdirAll(filepath.Join(rt, "homes", "abc"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(rt, "key.json"), []byte("{}"), 0o600))

	require.NoError(t, d.RemoveLegacyHomes())

	assert.False(t, exists(filepath.Join(rt, "homes")))
	assert.True(t, exists(filepath.Join(rt, "key.json")))
}

func noBoot(string) bool { return false }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
