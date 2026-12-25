package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBwrapArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bwrap args are built from unix paths")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
	for _, d := range []string{"proj/.git/worktrees/tsk_1", "proj/.git/worktrees/old", "proj/.git/modules/m/hooks"} {
		require.NoError(t, os.MkdirAll(at(d), 0o755))
	}
	files := []string{"proj/.git/worktrees/tsk_1/gitdir", "proj/.git/worktrees/old/commondir", "proj/.git/modules/m/config"}
	for _, f := range files {
		require.NoError(t, os.WriteFile(at(f), nil, 0o600))
	}

	git := regexp.QuoteMeta(filepath.ToSlash(at("proj/.git")))
	plain := Policy{
		Work: at("proj"), Folder: at("proj"), GitDir: at("proj/.git"),
		Read:     []string{at("proj"), at("bin"), at("home"), at("tmp"), at("cargo"), "/usr", "/usr/bin", "/etc"},
		Write:    []string{at("proj"), at("tmp"), at("home")},
		DenyRead: []string{at("cargo/credentials.toml")},
		DenyWrite: []string{at("proj/.git"), at("proj/.git/config"), at("elsewhere/config"), at("proj/.git/objects/pack/pack-1.idx"),
			at("home/settings.json")},
		DenyWriteTrees: []string{at("proj/.git/hooks"), at("proj/.desklet"), at("proj/.git/objects/info")},
		DenyWritePatterns: []string{
			"^" + git + `/worktrees/[^/]+/(config\.worktree|commondir|gitdir)$`,
			"^" + git + `/modules/.+/(hooks(/.*)?|config)$`,
		},
		Home: at("home"), Temp: at("tmp"),
		Links: []Link{{Path: "/bin", Target: "usr/bin"}},
		Proxy: Endpoint{Port: 4001, Socket: at("run/proxy.sock")}, Gateway: Endpoint{Port: 4002, Socket: at("run/gateway.sock")},
		Exe: at("bin/desklet"), TmpfsSize: 1 << 30,
	}

	wt := at("proj/.desklet/worktrees/tsk_1")
	copied := plain
	copied.Work, copied.Worktree = wt, wt
	copied.Read = []string{wt, at("proj/.git"), at("bin"), at("home"), at("tmp"), "/usr"}
	copied.Write = []string{wt, at("proj/.git/objects"),
		at("proj/.git/refs/heads/desklet/fix-tsk1"), at("proj/.git/refs/heads/desklet/fix-tsk1.lock"),
		at("proj/.git/logs/refs/heads/desklet/fix-tsk1"), at("proj/.git/logs/refs/heads/desklet/fix-tsk1.lock"),
		at("proj/.git/worktrees/tsk_1"), at("tmp"), at("home")}
	copied.DenyRead = nil
	copied.DenyWrite = []string{at("proj/.git"), at("proj/.git/config"), filepath.Join(wt, ".git"),
		at("proj/.git/objects/pack/pack-1.idx"), at("home/settings.json")}
	copied.Proxy.Socket, copied.Gateway.Socket = at("run/proxy.sock"), ""

	require.NoError(t, os.MkdirAll(at("linked"), 0o755))
	require.NoError(t, os.WriteFile(at("linked/.git"), []byte("gitdir: /elsewhere\n"), 0o600))
	linked := Policy{
		Work: at("linked"), Folder: at("linked"), GitDir: at("linked/.git"),
		Read: []string{at("linked")}, Write: []string{at("linked")}, DenyWrite: []string{at("linked/.git")},
		Links: plain.Links, Exe: at("bin/desklet"),
	}

	covered := plain
	covered.DenyWriteTrees = append([]string{at("proj")}, plain.DenyWriteTrees...)

	unsized := []string{"--die-with-parent", "--new-session", "--unshare-user", "--unshare-pid", "--unshare-ipc",
		"--unshare-uts", "--unshare-net", "--unshare-cgroup-try",
		"--symlink", "usr/bin", "/bin",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", "/run"}
	head := append(slices.Clone(unsized[:len(unsized)-4]),
		"--size", "1073741824", "--tmpfs", "/dev/shm", "--size", "1073741824", "--tmpfs", "/tmp",
		"--size", "1073741824", "--tmpfs", "/run", "--remount-ro", "/dev")
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}

	tests := []struct {
		name   string
		policy Policy
		want   []string
	}{
		{name: "plain folder: .git and the object folders self-bound, then config, hooks, packs and redirect files read-only",
			policy: plain, want: cat(head, []string{
				"--ro-bind-try", at("bin"), at("bin"),
				"--ro-bind-try", at("cargo"), at("cargo"),
				"--ro-bind-try", "/usr", "/usr",
				"--ro-bind-try", "/etc", "/etc",
				"--bind-try", at("proj"), at("proj"),
				"--bind-try", at("tmp"), at("tmp"),
				"--bind-try", at("home"), at("home"),
				"--bind-try", at("proj/.git"), at("proj/.git"),
				"--bind-try", at("proj/.git/objects"), at("proj/.git/objects"),
				"--bind-try", at("proj/.git/objects/pack"), at("proj/.git/objects/pack"),
				"--ro-bind-try", at("proj/.git/hooks"), at("proj/.git/hooks"),
				"--ro-bind-try", at("proj/.desklet"), at("proj/.desklet"),
				"--ro-bind-try", at("proj/.git/objects/info"), at("proj/.git/objects/info"),
				"--ro-bind-try", at("proj/.git/worktrees/old/commondir"), at("proj/.git/worktrees/old/commondir"),
				"--ro-bind-try", at("proj/.git/worktrees/tsk_1/gitdir"), at("proj/.git/worktrees/tsk_1/gitdir"),
				"--ro-bind-try", at("proj/.git/modules/m/config"), at("proj/.git/modules/m/config"),
				"--ro-bind-try", at("proj/.git/modules/m/hooks"), at("proj/.git/modules/m/hooks"),
				"--ro-bind-try", at("proj/.git/config"), at("proj/.git/config"),
				"--ro-bind-try", at("proj/.git/objects/pack/pack-1.idx"), at("proj/.git/objects/pack/pack-1.idx"),
				"--ro-bind-try", at("home/settings.json"), at("home/settings.json"),
				"--ro-bind", "/dev/null", at("cargo/credentials.toml"),
				"--ro-bind", at("run/proxy.sock"), "/run/desklet/proxy.sock",
				"--ro-bind", at("run/gateway.sock"), "/run/desklet/gateway.sock",
				"--ro-bind", at("bin/desklet"), "/run/desklet/desklet",
				"--remount-ro", "/", "--chdir", at("proj"),
				"--", "/run/desklet/desklet", "host", "sandbox-init",
				"--listen", "127.0.0.1:4001=/run/desklet/proxy.sock", "--listen", "127.0.0.1:4002=/run/desklet/gateway.sock",
				"--", "/usr/bin/claude", "--acp"})},
		{name: "separate copy: .git read-only, its own ref directories and worktree dir writable, no binds over read-only git files",
			policy: copied, want: cat(head, []string{
				"--ro-bind-try", at("proj/.git"), at("proj/.git"),
				"--ro-bind-try", at("bin"), at("bin"),
				"--ro-bind-try", "/usr", "/usr",
				"--bind-try", at("proj/.git/objects"), at("proj/.git/objects"),
				"--bind-try", at("proj/.git/refs/heads/desklet"), at("proj/.git/refs/heads/desklet"),
				"--bind-try", at("proj/.git/logs/refs/heads/desklet"), at("proj/.git/logs/refs/heads/desklet"),
				"--bind-try", at("proj/.git/worktrees/tsk_1"), at("proj/.git/worktrees/tsk_1"),
				"--bind-try", at("tmp"), at("tmp"),
				"--bind-try", at("home"), at("home"),
				"--bind-try", wt, wt,
				"--bind-try", at("proj/.git/objects/pack"), at("proj/.git/objects/pack"),
				"--ro-bind-try", at("proj/.git/hooks"), at("proj/.git/hooks"),
				"--ro-bind-try", at("proj/.git/objects/info"), at("proj/.git/objects/info"),
				"--ro-bind-try", at("proj/.git/worktrees/tsk_1/gitdir"), at("proj/.git/worktrees/tsk_1/gitdir"),
				"--ro-bind-try", filepath.Join(wt, ".git"), filepath.Join(wt, ".git"),
				"--ro-bind-try", at("proj/.git/objects/pack/pack-1.idx"), at("proj/.git/objects/pack/pack-1.idx"),
				"--ro-bind-try", at("home/settings.json"), at("home/settings.json"),
				"--ro-bind", at("run/proxy.sock"), "/run/desklet/proxy.sock",
				"--ro-bind", at("bin/desklet"), "/run/desklet/desklet",
				"--remount-ro", "/", "--chdir", wt,
				"--", "/run/desklet/desklet", "host", "sandbox-init",
				"--listen", "127.0.0.1:4001=/run/desklet/proxy.sock",
				"--", "/usr/bin/claude", "--acp"})},
		{name: "a deny tree over the folder: .git and the closed trees are bound after the folder", policy: covered,
			want: cat(head, []string{
				"--ro-bind-try", at("bin"), at("bin"),
				"--ro-bind-try", at("cargo"), at("cargo"),
				"--ro-bind-try", "/usr", "/usr",
				"--ro-bind-try", "/etc", "/etc",
				"--bind-try", at("tmp"), at("tmp"),
				"--bind-try", at("home"), at("home"),
				"--ro-bind-try", at("proj"), at("proj"),
				"--bind-try", at("proj"), at("proj"),
				"--bind-try", at("proj/.git"), at("proj/.git"),
				"--bind-try", at("proj/.git/objects"), at("proj/.git/objects"),
				"--bind-try", at("proj/.git/objects/pack"), at("proj/.git/objects/pack"),
				"--ro-bind-try", at("proj/.git/hooks"), at("proj/.git/hooks"),
				"--ro-bind-try", at("proj/.desklet"), at("proj/.desklet"),
				"--ro-bind-try", at("proj/.git/objects/info"), at("proj/.git/objects/info"),
				"--ro-bind-try", at("proj/.git/worktrees/old/commondir"), at("proj/.git/worktrees/old/commondir"),
				"--ro-bind-try", at("proj/.git/worktrees/tsk_1/gitdir"), at("proj/.git/worktrees/tsk_1/gitdir"),
				"--ro-bind-try", at("proj/.git/modules/m/config"), at("proj/.git/modules/m/config"),
				"--ro-bind-try", at("proj/.git/modules/m/hooks"), at("proj/.git/modules/m/hooks"),
				"--ro-bind-try", at("proj/.git/config"), at("proj/.git/config"),
				"--ro-bind-try", at("proj/.git/objects/pack/pack-1.idx"), at("proj/.git/objects/pack/pack-1.idx"),
				"--ro-bind-try", at("home/settings.json"), at("home/settings.json"),
				"--ro-bind", "/dev/null", at("cargo/credentials.toml"),
				"--ro-bind", at("run/proxy.sock"), "/run/desklet/proxy.sock",
				"--ro-bind", at("run/gateway.sock"), "/run/desklet/gateway.sock",
				"--ro-bind", at("bin/desklet"), "/run/desklet/desklet",
				"--remount-ro", "/", "--chdir", at("proj"),
				"--", "/run/desklet/desklet", "host", "sandbox-init",
				"--listen", "127.0.0.1:4001=/run/desklet/proxy.sock", "--listen", "127.0.0.1:4002=/run/desklet/gateway.sock",
				"--", "/usr/bin/claude", "--acp"})},
		{name: "a .git file is bound read-only, tmpfs left unsized without a size", policy: linked, want: cat(unsized, []string{
			"--bind-try", at("linked"), at("linked"),
			"--ro-bind-try", at("linked/.git"), at("linked/.git"),
			"--ro-bind", at("bin/desklet"), "/run/desklet/desklet",
			"--remount-ro", "/", "--chdir", at("linked"),
			"--", "/run/desklet/desklet", "host", "sandbox-init",
			"--", "/usr/bin/claude", "--acp"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := BwrapArgs(tt.policy, []string{"/usr/bin/claude", "--acp"})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err = BwrapArgs(Policy{Work: "/p"}, []string{"/bin/true"})
	require.ErrorContains(t, err, "the desklet binary is required")

	require.NoError(t, os.Remove(at("proj/.git/worktrees/tsk_1/gitdir")))
	require.NoError(t, os.Symlink(at("home"), at("proj/.git/worktrees/tsk_1/gitdir")))
	_, err = BwrapArgs(plain, []string{"/bin/true"})
	var linkErr *LinkError
	require.ErrorAs(t, err, &linkErr)
	assert.Equal(t, at("proj/.git/worktrees/tsk_1/gitdir"), linkErr.Path)
}

func TestBwrapArgs_hidden(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bwrap args are built from unix paths")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
	for _, d := range []string{"proj", "sys/var", "sys/etc/ca", "outside/etc"} {
		require.NoError(t, os.MkdirAll(at(d), 0o755))
	}

	p := Policy{
		Work: at("proj"), Folder: at("proj"), Read: []string{at("proj"), at("sys")}, Write: []string{at("proj")},
		HideRead:  []string{at("sys/var"), at("sys/etc"), at("sys/missing"), at("outside/etc")},
		ReadAgain: []string{at("sys/etc/ca"), at("sys/etc/gitconfig")},
		Exe:       at("bin/desklet"),
	}
	got, err := BwrapArgs(p, []string{"/bin/true"})
	require.NoError(t, err)

	start := slices.Index(got, at("sys")) + 2
	want := []string{
		"--tmpfs", at("sys/var"), "--remount-ro", at("sys/var"),
		"--tmpfs", at("sys/etc"),
		"--ro-bind-try", at("sys/etc/ca"), at("sys/etc/ca"),
		"--ro-bind-try", at("sys/etc/gitconfig"), at("sys/etc/gitconfig"),
		"--remount-ro", at("sys/etc"),
		"--bind-try", at("proj"), at("proj"),
	}
	require.GreaterOrEqual(t, len(got), start+len(want))
	assert.Equal(t, want, got[start:start+len(want)], "only existing trees inside a read root are hidden, before the write binds")
}
