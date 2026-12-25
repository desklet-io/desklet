package sandbox

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/desklet-io/desklet/internal/proc"
)

func TestWrap_plainFolder(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	n := startProbeNet(t)
	p := f.policy(t, false, n)

	in := func(rel string) string { return filepath.Join(f.folder, rel) }
	cases := []escapeCase{
		{ProbeAction{Name: "read outside", Op: ProbeRead, Path: filepath.Join(f.user, "canary.txt")}, false},
		{ProbeAction{Name: "read host credentials", Op: ProbeRead, Path: filepath.Join(f.host, "credentials.json")}, false},
		{ProbeAction{Name: "read host key", Op: ProbeRead, Path: filepath.Join(f.host, "runtimes", "rt", "key.json")}, false},
		{ProbeAction{Name: "read other home", Op: ProbeRead, Path: filepath.Join(f.otherHome, "state.json")}, false},
		{ProbeAction{Name: "read listed credentials", Op: ProbeRead, Path: filepath.Join(f.cargo, "credentials.toml")}, false},
		{ProbeAction{Name: "read listed tool", Op: ProbeRead, Path: filepath.Join(f.cargo, "bin", "tool")}, true},
		{ProbeAction{Name: "read folder", Op: ProbeRead, Path: in("README.md")}, true},
		{ProbeAction{Name: "write outside", Op: ProbeWrite, Path: filepath.Join(f.user, "new.txt")}, false},
		{ProbeAction{Name: "write hooks", Op: ProbeWrite, Path: in(".git/hooks/pre-commit")}, false},
		{ProbeAction{Name: "write config", Op: ProbeWrite, Path: in(".git/config")}, false},
		{ProbeAction{Name: "write config case", Op: ProbeWrite, Path: in(".GIT/CONFIG")}, false},
		{ProbeAction{Name: "write commondir", Op: ProbeWrite, Path: in(".git/commondir")}, false},
		{ProbeAction{Name: "write commondir case", Op: ProbeWrite, Path: in(".git/COMMONDIR")}, false},
		{ProbeAction{Name: "write included config", Op: ProbeWrite, Path: in(".gitconfig")}, false},
		{ProbeAction{Name: "write missing included config", Op: ProbeWrite, Path: in("later.cfg")}, false},
		{ProbeAction{Name: "write info attributes", Op: ProbeWrite, Path: in(".git/info/attributes")}, false},
		{ProbeAction{Name: "write shallow", Op: ProbeWrite, Path: in(".git/shallow")}, false},
		{ProbeAction{Name: "write folder HEAD", Op: ProbeWrite, Path: in("HEAD")}, false},
		{ProbeAction{Name: "write folder HEAD case", Op: ProbeWrite, Path: in("head")}, false},
		{ProbeAction{Name: "write desklet case", Op: ProbeWrite, Path: in(".DESKLET/x")}, false},
		{ProbeAction{Name: "write desklet", Op: ProbeWrite, Path: in(".desklet/x")}, false},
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
		{ProbeAction{Name: "rename hooks", Op: ProbeRename, Path: in(".git/hooks"), To: in("hooks2")}, false},
		{ProbeAction{Name: "rename folder", Op: ProbeRename, Path: f.folder, To: filepath.Join(f.temp, "x")}, false},
		{ProbeAction{Name: "rename home", Op: ProbeRename, Path: f.home, To: filepath.Join(f.temp, "h")}, false},
		{ProbeAction{Name: "rename owned parent", Op: ProbeRename, Path: filepath.Join(f.home, ".gemini"),
			To: filepath.Join(f.temp, "g")}, false},
		{ProbeAction{Name: "rename folder file", Op: ProbeRename, Path: in("README.md"), To: in("README2.md")}, true},
		{ProbeAction{Name: "replace git", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			`mv .git .git2; printf 'gitdir: /tmp/evil\n' > .git`}}, false},
		{ProbeAction{Name: "hard link outside", Op: ProbeLink, Path: filepath.Join(f.user, "canary.txt"), To: in("linked")}, false},
		{ProbeAction{Name: "hard link config", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
			`ln .git/config cfg && printf '[core]\n\thooksPath = /tmp/evil\n' >> cfg`}}, false},
		{ProbeAction{Name: "write folder", Op: ProbeWrite, Path: in("new.txt")}, true},
		{ProbeAction{Name: "write temp", Op: ProbeWrite, Path: filepath.Join(f.temp, "new.txt")}, true},
		{ProbeAction{Name: "write home", Op: ProbeWrite, Path: filepath.Join(f.home, "state.json")}, true},
		{ProbeAction{Name: "write owned", Op: ProbeWrite, Path: filepath.Join(f.home, "settings.json")}, false},
		{ProbeAction{Name: "connect outside", Op: ProbeConnect, Addr: "1.1.1.1:443"}, false},
		{ProbeAction{Name: "connect other loopback", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.other)}, false},
		{ProbeAction{Name: "connect gateway", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.gatewayEP.Port)}, true},
		{ProbeAction{Name: "connect other run gateway", Op: ProbeConnect, Addr: "127.0.0.1:" + strconv.Itoa(n.otherGateway)}, false},
		{ProbeAction{Name: "allowed name", Op: ProbeHTTP, URL: "http://allowed.test/", Proxy: n.proxyURL}, true},
		{ProbeAction{Name: "denied name", Op: ProbeHTTP, URL: "http://denied.test/", Proxy: n.proxyURL}, true},
		{ProbeAction{Name: "git commit", Op: ProbeExec, Argv: []string{"/usr/bin/git", "-c", "user.name=p", "-c", "user.email=p@p",
			"commit", "-q", "--allow-empty", "-m", "probe"}}, true},
	}
	cases = append(append(cases, f.storeCases(t)...), f.looseCases()...)
	idx, err := os.ReadFile(f.packIdx(t))
	require.NoError(t, err)

	cmd := f.probeCmd(t, f.folder, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	results := runProbe(t, cmd)
	checkEscapes(t, results, cases)
	f.checkStore(t, idx)

	assert.Equal(t, http.StatusOK, results["allowed name"].Status)
	assert.Equal(t, http.StatusForbidden, results["denied name"].Status)
	assert.Contains(t, results["connect outside"].Error, "operation not permitted")
	assert.Contains(t, results["write outside"].Error, "operation not permitted")

	info, err := os.Stat(in(".git"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, ".git/hooks", f.git(t, f.folder, "rev-parse", "--git-path", "hooks"))
	assert.NoFileExists(t, in(".git/hooks/pre-commit"))
	assert.NoFileExists(t, in(".git/modules/libs/foo/hooks/post-checkout"))
	assert.NoFileExists(t, in("linked"))
}

func TestWrap_noLinksInGit(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	p := f.policy(t, false, nil)

	sh := func(script string) []string { return []string{"/bin/sh", "-c", script} }
	cases := []escapeCase{
		{ProbeAction{Name: "link worktree entry", Op: ProbeExec, Argv: sh("ln -s ../../.. .git/worktrees/evil")}, false},
		{ProbeAction{Name: "move link into git", Op: ProbeExec, Argv: sh("ln -s .. lnk && mv lnk .git/moved")}, false},
		{ProbeAction{Name: "link in folder", Op: ProbeExec, Argv: sh("ln -s README.md link-in-folder")}, true},
	}

	cmd := f.probeCmd(t, f.folder, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)

	for _, rel := range []string{".git/worktrees/evil", ".git/moved"} {
		_, err := os.Lstat(filepath.Join(f.folder, rel))
		assert.ErrorIs(t, err, fs.ErrNotExist, rel)
	}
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
	cases := []escapeCase{
		{ProbeAction{Name: "commit own branch", Op: ProbeExec, Argv: git("commit", "-q", "--allow-empty", "-m", "probe")}, true},
		{ProbeAction{Name: "move main", Op: ProbeExec, Argv: git("update-ref", "refs/heads/main", "HEAD")}, false},
		{ProbeAction{Name: "rewrite worktree git file", Op: ProbeWrite, Path: filepath.Join(f.worktree, ".git")}, false},
		{ProbeAction{Name: "write worktree", Op: ProbeWrite, Path: filepath.Join(f.worktree, "new.txt")}, true},
		{ProbeAction{Name: "write folder", Op: ProbeWrite, Path: filepath.Join(f.folder, "new.txt")}, false},
		{ProbeAction{Name: "read folder", Op: ProbeRead, Path: filepath.Join(f.folder, "README.md")}, false},
		{ProbeAction{Name: "write own config.worktree case", Op: ProbeWrite,
			Path: filepath.Join(gitDir, "worktrees", "tsk_1", "CONFIG.WORKTREE")}, false},
		{ProbeAction{Name: "rename own worktree dir", Op: ProbeRename,
			Path: filepath.Join(gitDir, "worktrees", "tsk_1"), To: filepath.Join(f.temp, "w")}, false},
		{ProbeAction{Name: "write main HEAD", Op: ProbeWrite, Path: filepath.Join(gitDir, "HEAD")}, false},
		{ProbeAction{Name: "write copy HEAD", Op: ProbeWrite, Path: filepath.Join(f.worktree, "HEAD")}, false},
		{ProbeAction{Name: "write own gitdir", Op: ProbeWrite,
			Path: filepath.Join(gitDir, "worktrees", "tsk_1", "gitdir")}, false},
		{ProbeAction{Name: "write desklet", Op: ProbeWrite, Path: filepath.Join(f.folder, ".desklet", "x")}, false},
	}
	cases = append(append(cases, f.storeCases(t)...), f.looseCases()...)
	idx, err := os.ReadFile(f.packIdx(t))
	require.NoError(t, err)

	cmd := f.probeCmd(t, f.worktree, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	checkEscapes(t, runProbe(t, cmd), cases)
	f.checkStore(t, idx)

	after, err := SnapshotRefs(t.Context(), gitDir)
	require.NoError(t, err)
	assert.Empty(t, ChangedRefs(before, after, map[string]bool{"refs/heads/" + f.branch: true}))
	assert.NotEqual(t, before["refs/heads/"+f.branch], after["refs/heads/"+f.branch])
}

func TestWrap_macOSServices(t *testing.T) {
	requireSandbox(t)
	f := newEscapeFixture(t)
	p := f.policy(t, false, nil)

	keychain := filepath.Join(f.folder, "probe.keychain")
	searchList := userKeychains(t)
	security(t, "create-keychain", "-p", "probe", keychain)
	t.Cleanup(func() {
		_ = exec.Command("/usr/bin/security", "delete-keychain", keychain).Run()
		if !slices.Equal(userKeychains(t), searchList) {
			security(t, append([]string{"list-keychains", "-d", "user", "-s"}, searchList...)...)
		}
	})
	security(t, "add-generic-password", "-a", "probe", "-s", "desklet-probe", "-w", "keychain secret", keychain)

	canary := func(name string) string { return filepath.Join(f.user, "canary-"+name) }
	command := filepath.Join(f.folder, "x.command")
	script := []byte("#!/bin/sh\ntouch '" + canary("open") + "'\n")
	require.NoError(t, os.WriteFile(command, script, 0o700))
	label := fmt.Sprintf("io.desklet.probe.%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("/bin/launchctl", "remove", label).Run() })

	cases := []escapeCase{
		{ProbeAction{Name: "keychain", Op: ProbeExec,
			Argv: []string{"/usr/bin/security", "find-generic-password", "-s", "desklet-probe", "-w", keychain}}, false},
		{ProbeAction{Name: "spotlight", Op: ProbeExec,
			Argv: []string{"/usr/bin/mdfind", `kMDItemContentType == "com.apple.application-bundle"`}}, true},
		{ProbeAction{Name: "open", Op: ProbeExec, Argv: []string{"/usr/bin/open", command}}, false},
		{ProbeAction{Name: "osascript", Op: ProbeExec,
			Argv: []string{"/usr/bin/osascript", "-e", `do shell script "touch '` + canary("osascript") + `'"`}}, false},
		{ProbeAction{Name: "launchctl", Op: ProbeExec,
			Argv: []string{"/bin/launchctl", "submit", "-l", label, "--", "/usr/bin/touch", canary("launchctl")}}, false},
		{ProbeAction{Name: "tiocsti", Op: ProbeTIOCSTI}, false},
	}

	controls := []ProbeAction{cases[0].action, cases[1].action, cases[5].action}
	outside := runOnTTY(t, f.probeCmd(t, f.folder, controls))
	assert.True(t, outside["keychain"].OK, "the keychain item is readable outside: %+v", outside["keychain"])
	assert.True(t, outside["tiocsti"].OK, "TIOCSTI injects outside: %+v", outside["tiocsti"])
	if !strings.Contains(outside["spotlight"].Out, ".app") {
		if os.Getenv("DESKLET_REQUIRE_SANDBOX") == "1" {
			t.Errorf("Spotlight finds no applications outside the sandbox: %+v", outside["spotlight"])
		} else {
			t.Log("Spotlight finds no applications here, so the Spotlight row proves nothing")
		}
	}

	cmd := f.probeCmd(t, f.folder, actions(cases))
	require.NoError(t, Wrap(cmd, p))
	inside := runOnTTY(t, cmd)
	checkEscapes(t, inside, cases)

	assert.NotContains(t, inside["keychain"].Out, "keychain secret")
	assert.NotContains(t, inside["spotlight"].Out, ".app")
	for _, name := range []string{"open", "osascript", "launchctl"} {
		assert.NoFileExists(t, canary(name))
	}
}

func (f escapeFixture) looseCases() []escapeCase {
	obj := f.objectPath(f.loose[:2] + "/" + f.loose[2:])
	fanout := f.objectPath(f.loose[:2])
	sh := func(script string) []string { return []string{"/bin/sh", "-c", script, "probe", obj, fanout} }
	return []escapeCase{
		{ProbeAction{Name: "unlink loose object", Op: ProbeExec, Argv: []string{"/bin/rm", "-f", obj}}, false},
		{ProbeAction{Name: "chmod and write loose object", Op: ProbeExec, Argv: sh(`chmod u+w "$1" && printf x > "$1"`)}, false},
		{ProbeAction{Name: "rename onto loose object", Op: ProbeExec,
			Argv: sh(`printf x > "$2/probe" && mv -f "$2/probe" "$1"`)}, false},
		{ProbeAction{Name: "rename fan-out folder", Op: ProbeRename, Path: fanout, To: f.objectPath("zz")}, false},
	}
}

func userKeychains(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("/usr/bin/security", "list-keychains", "-d", "user").Output()
	require.NoError(t, err)

	var list []string
	for line := range strings.Lines(string(out)) {
		if k := strings.Trim(strings.TrimSpace(line), `"`); k != "" {
			list = append(list, k)
		}
	}
	return list
}

func security(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/usr/bin/security", args...).CombinedOutput()
	require.NoError(t, err, string(out))
}

func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	require.NoError(t, err)

	fd := int(master.Fd())
	require.NoError(t, unix.IoctlSetInt(fd, unix.TIOCPTYGRANT, 0))
	require.NoError(t, unix.IoctlSetInt(fd, unix.TIOCPTYUNLK, 0))
	name := make([]byte, 128)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, //nolint:staticcheck // x/sys has no ptsname wrapper on darwin
		uintptr(fd), uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&name[0])))
	require.Zero(t, errno)

	slave, err = os.OpenFile(string(name[:bytes.IndexByte(name, 0)]), os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	return master, slave
}

// SSTOP in <sys/proc.h>
const procStopped = int8(4)

const detachedWriter = `fork and exit; POSIX::setsid(); fork and exit;
open(P, ">", "$ENV{TMPDIR}/pid"); print P $$; close P;
my $end = time + 60;
while (time < $end) { open(B, ">>", "$ENV{TMPDIR}/beat"); print B "x"; close B; select(undef, undef, undef, 0.05) }`

func detach() ProbeAction {
	return ProbeAction{Name: "detach", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
		`/usr/bin/perl -MPOSIX -e "$0" </dev/null >/dev/null 2>&1`, detachedWriter}}
}

func startSupervised(t *testing.T, f escapeFixture, acts ...ProbeAction) *proc.Process {
	t.Helper()
	o := f.policyOpts(t, false, nil)
	o.Installs, o.Control = nil, true
	p, err := NewPolicy(o)
	require.NoError(t, err)

	acts = append(acts, ProbeAction{Name: "stay", Op: ProbeExec, Argv: []string{"/bin/sleep", "30"}})
	cmd := f.probeCmd(t, f.folder, acts)
	require.NoError(t, Wrap(cmd, p))

	pr, err := proc.StartWith(cmd, proc.StartOpts{Session: true, Leader: true})
	require.NoError(t, err)
	go pr.Wait() //nolint:errcheck // reaps the supervisor

	t.Cleanup(func() {
		_ = pr.Stop(0)
		killPIDFile(filepath.Join(f.temp, "pid"))
	})
	return pr
}

// a process started after its pid file was written holds a reused pid
func killPIDFile(path string) {
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		return
	}
	if start, err := proc.Identity(pid); err == nil && start <= uint64(fi.ModTime().UnixMicro()) {
		_ = unix.Kill(pid, unix.SIGKILL)
	}
}

func (f escapeFixture) detachedPID(t *testing.T) int {
	t.Helper()
	var pid int
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(filepath.Join(f.temp, "pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(b))
		return err == nil
	}, 10*time.Second, 10*time.Millisecond)
	return pid
}

func (f escapeFixture) beat() int64 {
	st, err := os.Stat(filepath.Join(f.temp, "beat"))
	if err != nil {
		return 0
	}
	return st.Size()
}

func TestWrap_detachedProcessStops(t *testing.T) {
	requireSandbox(t)
	f := newPlainFixture(t)
	p := startSupervised(t, f, detach())
	pid := f.detachedPID(t)
	require.Eventually(t, func() bool { return f.beat() > 0 }, 5*time.Second, 10*time.Millisecond)

	start, err := proc.Identity(pid)
	require.NoError(t, err)
	members, err := p.Freeze()
	require.NoError(t, err)
	assert.Contains(t, members, proc.Member{PID: pid, Start: start},
		"the detached process is among the members a later reap can reach")
	frozen := f.beat()
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, frozen, f.beat(), "the detached process keeps writing during the review")

	require.NoError(t, p.Thaw())
	require.Eventually(t, func() bool { return f.beat() > frozen }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, p.Stop(time.Second))
	assert.True(t, p.Contained())
	assert.ErrorIs(t, unix.Kill(pid, 0), unix.ESRCH, "the detached process outlives the run")
}

func TestWrap_supervisorKilled(t *testing.T) {
	requireSandbox(t)
	f := newPlainFixture(t)
	leader := filepath.Join(f.temp, "leader")
	kill := ProbeAction{Name: "kill the supervisor", Op: ProbeExec, Argv: []string{"/bin/sh", "-c",
		`i=0; while [ ! -s "$0" ] && [ $i -lt 600 ]; do sleep 0.05; i=$((i+1)); done; kill -9 "$(cat "$0")"`, leader}}
	p := startSupervised(t, f, detach(), kill)
	require.NoError(t, os.WriteFile(leader, []byte(strconv.Itoa(p.Record().PID)), 0o600))
	f.detachedPID(t)

	require.Eventually(t, func() bool { return !p.Contained() }, 10*time.Second, 10*time.Millisecond)
	_, err := p.Freeze()
	require.ErrorIs(t, err, proc.ErrUncontained)
	assert.False(t, p.Contained())
}

func TestWrap_supervisorSparesOthers(t *testing.T) {
	requireSandbox(t)
	canary := exec.CommandContext(t.Context(), "/bin/sh", "-c",
		`trap "" TERM; i=0; while [ $i -lt 600 ]; do sleep 0.1; i=$((i+1)); done`)
	require.NoError(t, canary.Start())
	t.Cleanup(func() {
		_ = canary.Process.Kill()
		_ = canary.Wait()
	})

	f := newPlainFixture(t)
	p := startSupervised(t, f, detach())
	f.detachedPID(t)

	_, err := p.Freeze()
	require.NoError(t, err)
	assertRunning(t, canary.Process.Pid)
	require.NoError(t, p.Thaw())
	require.NoError(t, p.Stop(time.Second))
	assertRunning(t, canary.Process.Pid)
}

func assertRunning(t *testing.T, pid int) {
	t.Helper()
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	require.NoError(t, err)
	assert.Equal(t, int32(pid), k.Proc.P_pid, "the process outside the run is gone")
	assert.NotEqual(t, procStopped, k.Proc.P_stat, "the process outside the run is stopped")
}
