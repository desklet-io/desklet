package proc

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

const hasGroups = false

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func newSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

func running(p ident) bool {
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(p.pid))
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(ph) }()

	start, err := created(ph)
	return err == nil && start == p.start && !exited(ph)
}

func kill(p ident) {
	_, _ = Reap(Record{PID: p.pid, Start: p.start})
}

func TestStart_jobHoldsGrandchild(t *testing.T) {
	p, kids := startLeader(t, "group", false)

	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(kids[0].pid))
	require.NoError(t, err)
	defer func() { _ = windows.CloseHandle(ph) }()

	var in int32
	ok, _, callErr := isProcessInJob.Call(uintptr(ph), uintptr(p.job), uintptr(unsafe.Pointer(&in)))
	require.NotZero(t, ok, callErr)
	assert.NotZero(t, in)
}

func TestIdentity_exited(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "exit")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Wait() })

	require.Eventually(t, func() bool {
		ph, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
		if err != nil {
			return false
		}
		defer func() { _ = windows.CloseHandle(ph) }()
		return exited(ph)
	}, lifetime/2, 10*time.Millisecond)

	_, err := Identity(cmd.Process.Pid)
	assert.ErrorIs(t, err, errGone)
}

func writeLimits() { os.Exit(0) }
