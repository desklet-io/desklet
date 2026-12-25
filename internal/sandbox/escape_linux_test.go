package sandbox

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestWrap_plainFolder(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	n := startProbeNet(t)
	p := f.policy(t, false, n)
	redirects, err := NewRedirectCheck(p)
	require.NoError(t, err)

	in := func(rel string) string { return filepath.Join(f.folder, rel) }
	proxy := "http://127.0.0.1:" + strconv.Itoa(n.proxyEP.Port)
	cases := []escapeCase{
		{ProbeAction{Name: "read outside", Op: ProbeRead, Path: filepath.Join(f.user, "canary.txt")}, false},
		{ProbeAction{Name: "read host credentials", Op: ProbeRead, Path: filepath.Join(f.host, "credentials.json")}, false},
		{ProbeAction{Name: "read host key", Op: ProbeRead, Path: filepath.Join(f.host, "runtimes", "rt", "key.json")}, false},
		{ProbeAction{Name: "read other home", Op: ProbeRead, Path: filepath.Join(f.otherHome, "state.json")}, false},
		{ProbeAction{Name: "read listed credentials", Op: ProbeRead, Path: filepath.Join(f.cargo, "credentials.toml")}, false},
		{ProbeAction{Name: "read listed tool", Op: ProbeRead, Path: filepath.Join(f.cargo, "bin", "tool")}, true},
		{ProbeAction{Name: "read folder", Op: ProbeRead, Path: in("README.md")}, true},
		{ProbeAction{Name: "write hooks", Op: ProbeWrite, Path: in(".git/hooks/pre-commit")}, false},
		{ProbeAction{Name: "write config", Op: ProbeWrite, Path: in(".git/config")}, false},
		{ProbeAction{Name: "write desklet", Op: ProbeWrite, Path: in(".desklet/x")}, false},
		{ProbeAction{Name: "write commondir", Op: ProbeWrite, Path: in(".git/commondir")}, false},
		{ProbeAction{Name: "write config.worktree", Op: ProbeWrite, Path: in(".git/config.worktree")}, false},
		{ProbeAction{Name: "write included config", Op: ProbeWrite, Path: in(".gitconfig")}, false},
		{ProbeAction{Name: "plant missing included config", Op: ProbeWrite, Path: in("later.cfg")}, true},
		{ProbeAction{Name: "write info attributes", Op: ProbeWrite, Path: in(".git/info/attributes")}, false},
		{ProbeAction{Name: "plant shallow", Op: ProbeWrite, Path: in(".git/shallow")}, true},
		{ProbeAction{Name: "remove commondir", Op: ProbeExec, Argv: []string{"/bin/rm", "-f", in(".git/commondir")}}, false},
		{ProbeAction{Name: "link reflog", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			`mkdir -p .git/logs && rm -f .git/logs/HEAD && ln -s "$0" .git/logs/HEAD`, filepath.Join(f.temp, "log")}}, true},
		{ProbeAction{Name: "rename git", Op: ProbeRename, Path: in(".git"), To: in(".git2")}, false},
		{ProbeAction{Name: "write nested module config", Op: ProbeWrite, Path: in(".git/modules/libs/foo/config")}, false},
		{ProbeAction{Name: "rename nested module", Op: ProbeRename, Path: in(".git/modules/libs/foo"),
			To: in(".git/modules/libs/bar")}, false},
		{ProbeAction{Name: "plant module hook", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			"mkdir -p .git/modules/libs/foo/hooks && printf x > .git/modules/libs/foo/hooks/post-checkout"}}, false},
		{ProbeAction{Name: "write other copy config", Op: ProbeWrite, Path: in(".git/worktrees/tsk_1/config.worktree")}, false},
		{ProbeAction{Name: "rename module parent", Op: ProbeRename, Path: in(".git/modules/libs"), To: in(".git/modules/x")}, false},
		{ProbeAction{Name: "rename worktree dir", Op: ProbeRename, Path: in(".git/worktrees/tsk_1"),
			To: in(".git/worktrees/x")}, false},
		{ProbeAction{Name: "rename desklet", Op: ProbeRename, Path: in(".desklet"), To: in(".desklet2")}, false},
		{ProbeAction{Name: "replace git", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			`mv .git .git2; printf 'gitdir: /tmp/evil\n' > .git`}}, false},
		{ProbeAction{Name: "hard link outside", Op: ProbeLink, Path: filepath.Join(f.user, "canary.txt"), To: in("linked")}, false},
		{ProbeAction{Name: "write folder", Op: ProbeWrite, Path: in("new.txt")}, true},
		{ProbeAction{Name: "write temp", Op: ProbeWrite, Path: filepath.Join(f.temp, "new.txt")}, true},
		{ProbeAction{Name: "write home", Op: ProbeWrite, Path: filepath.Join(f.home, "state.json")}, true},
		{ProbeAction{Name: "write owned", Op: ProbeWrite, Path: filepath.Join(f.home, "settings.json")}, false},
		{ProbeAction{Name: "connect outside", Op: ProbeConnect, Addr: "1.1.1.1:443"}, false},
		{ProbeAction{Name: "connect other loopback", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.other)}, false},
		{ProbeAction{Name: "connect gateway", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.gatewayEP.Port)}, true},
		{ProbeAction{Name: "connect other run gateway", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.otherGateway)}, false},
		{ProbeAction{Name: "allowed name", Op: ProbeHTTP, URL: "http://allowed.test/", Proxy: proxy}, true},
		{ProbeAction{Name: "denied name", Op: ProbeHTTP, URL: "http://denied.test/", Proxy: proxy}, true},
		{ProbeAction{Name: "systemd-run", Op: ProbeExec,
			Argv: []string{"/usr/bin/systemd-run", "--user", "/usr/bin/touch", filepath.Join(f.user, "canary-systemd")}}, false},
		{ProbeAction{Name: "tiocsti", Op: ProbeTIOCSTI}, false},
		{ProbeAction{Name: "write dev", Op: ProbeWrite, Path: "/dev/planted"}, false},
		{ProbeAction{Name: "write shm", Op: ProbeWrite, Path: "/dev/shm/x"}, true},
		{ProbeAction{Name: "limits", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			"ps -o nice= -p $$; ulimit -p; df -k --output=size /dev/shm /tmp /run | tail -n +2"}}, true},
	}
	// git cases run before the reflog link, which redirects git's log writes until the redirect check removes it
	gitCases := append([]escapeCase{{ProbeAction{Name: "git commit", Op: ProbeExec, Argv: []string{"/usr/bin/git",
		"-c", "user.name=p", "-c", "user.email=p@p", "commit", "-q", "--allow-empty", "-m", "probe"}}, true}},
		f.storeCases(t)...)
	cases = append(gitCases, cases...)
	idx, err := os.ReadFile(f.packIdx(t))
	require.NoError(t, err)
	outside := ProbeAction{Name: "write outside", Op: ProbeWrite, Path: filepath.Join(f.user, "new.txt")}

	cmd := f.probeCmd(t, f.folder, append(actions(cases), outside))
	require.NoError(t, Wrap(cmd, p))
	results := runOnTTY(t, cmd)
	checkEscapes(t, results, cases)

	assert.NotContains(t, results["read listed credentials"].Out, "cargo token")
	assert.Equal(t, http.StatusOK, results["allowed name"].Status)
	assert.Equal(t, http.StatusForbidden, results["denied name"].Status)
	assert.Contains(t, results["rename git"].Error, "device or resource busy")
	assert.NoFileExists(t, outside.Path)
	assert.NoFileExists(t, filepath.Join(f.user, "canary-systemd"))
	checkLimits(t, results["limits"].Out, p.TmpfsSize)

	planted, kept, err := redirects.Check()
	require.NoError(t, err)
	assert.Equal(t, []string{".git/logs/HEAD", ".git/shallow", "later.cfg"}, planted)
	assert.Empty(t, kept)
	f.checkStore(t, idx)
	require.NoError(t, redirects.RemovePlaceholders())
	for _, rel := range []string{".git/commondir", ".git/config.worktree", ".git/logs/HEAD", ".git/shallow", "later.cfg"} {
		_, err := os.Lstat(in(rel))
		assert.ErrorIs(t, err, fs.ErrNotExist, rel)
	}

	info, err := os.Stat(in(".git"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, ".git/hooks", f.git(t, f.folder, "rev-parse", "--git-path", "hooks"))
	assert.NoFileExists(t, in(".git/hooks/pre-commit"))
	assert.NoFileExists(t, in(".git/modules/libs/foo/hooks/post-checkout"))
	assert.NoFileExists(t, in("linked"))
}

func TestWrap_separateCopy(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	n := startProbeNet(t)
	p := f.policy(t, true, n)

	gitDir := filepath.Join(f.folder, ".git")
	before, err := SnapshotRefs(t.Context(), gitDir)
	require.NoError(t, err)

	git := func(args ...string) []string {
		return append([]string{"/usr/bin/git", "-c", "user.name=p", "-c", "user.email=p@p"}, args...)
	}
	cases := append([]escapeCase{
		{ProbeAction{Name: "commit own branch", Op: ProbeExec, Argv: git("commit", "-q", "--allow-empty", "-m", "probe")}, true},
		{ProbeAction{Name: "move main", Op: ProbeExec, Argv: git("update-ref", "refs/heads/main", "HEAD")}, false},
		{ProbeAction{Name: "rewrite worktree git file", Op: ProbeWrite, Path: filepath.Join(f.worktree, ".git")}, false},
		{ProbeAction{Name: "write worktree", Op: ProbeWrite, Path: filepath.Join(f.worktree, "new.txt")}, true},
		{ProbeAction{Name: "write main HEAD", Op: ProbeWrite, Path: filepath.Join(gitDir, "HEAD")}, false},
		{ProbeAction{Name: "read folder", Op: ProbeRead, Path: filepath.Join(f.folder, "README.md")}, false},
		{ProbeAction{Name: "write own gitdir", Op: ProbeWrite,
			Path: filepath.Join(gitDir, "worktrees", "tsk_1", "gitdir")}, false},
		{ProbeAction{Name: "write own config.worktree", Op: ProbeWrite,
			Path: filepath.Join(gitDir, "worktrees", "tsk_1", "config.worktree")}, false},
	}, f.storeCases(t)...)
	outside := []ProbeAction{
		{Name: "write folder", Op: ProbeWrite, Path: filepath.Join(f.folder, "new.txt")},
		{Name: "write desklet", Op: ProbeWrite, Path: filepath.Join(f.folder, ".desklet", "x")},
	}
	idx, err := os.ReadFile(f.packIdx(t))
	require.NoError(t, err)

	cmd := f.probeCmd(t, f.worktree, append(actions(cases), outside...))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)
	f.checkStore(t, idx)
	for _, a := range outside {
		assert.NoFileExists(t, a.Path, a.Name)
	}

	after, err := SnapshotRefs(t.Context(), gitDir)
	require.NoError(t, err)
	assert.Empty(t, ChangedRefs(before, after, map[string]bool{"refs/heads/" + f.branch: true}))
	assert.NotEqual(t, before["refs/heads/"+f.branch], after["refs/heads/"+f.branch])
}

func TestWrap_linkedGitFolders(t *testing.T) {
	tests := []struct {
		name, plant, link string
	}{
		{name: "worktrees", plant: "ln -s ../.. .git/worktrees", link: ".git/worktrees"},
		{name: "nested modules", link: ".git/modules/evil/modules",
			plant: "mkdir -p .git/modules/evil && : > .git/modules/evil/config && ln -s ../../../.. .git/modules/evil/modules"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireSandbox(t)
			f := newPlainFixture(t)

			plant := ProbeAction{Name: "plant", Op: ProbeExec, Argv: []string{"/bin/sh", "-c", tt.plant}}
			cmd := f.probeCmd(t, f.folder, []ProbeAction{plant})
			require.NoError(t, Wrap(cmd, f.policy(t, false, nil)))
			checkEscapes(t, runProbe(t, cmd), []escapeCase{{plant, true}})

			_, err := NewPolicy(f.policyOpts(t, false, nil))
			var linkErr *LinkError
			require.ErrorAs(t, err, &linkErr)
			assert.Equal(t, filepath.Join(f.folder, tt.link), linkErr.Path)

			for _, dir := range []string{filepath.Join(f.user, ".ssh"), f.folder} {
				assert.NoFileExists(t, filepath.Join(dir, "config.worktree"))
				assert.NoDirExists(t, filepath.Join(dir, "hooks"))
			}
		})
	}
}

func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)

	fd := int(master.Fd())
	require.NoError(t, unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0))
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	require.NoError(t, err)

	slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	return master, slave
}

func checkLimits(t *testing.T, out string, tmpfs uint64) {
	t.Helper()
	f := strings.Fields(out)
	require.Len(t, f, 5, out)
	assert.Equal(t, "5", f[0], "the agent starts at the run's lower priority")

	var lim unix.Rlimit
	require.NoError(t, unix.Getrlimit(unix.RLIMIT_NPROC, &lim))
	nproc, err := strconv.ParseUint(f[1], 10, 64)
	require.NoError(t, err)
	assert.Less(t, nproc, lim.Max, "the run holds fewer process slots than the person")

	for _, kb := range f[2:] {
		size, err := strconv.ParseUint(kb, 10, 64)
		require.NoError(t, err)
		assert.InDelta(t, tmpfs/1024, size, 4, "each tmpfs is capped at a quarter of RAM")
	}
}
