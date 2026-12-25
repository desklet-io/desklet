package proc

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// os/exec closes the main thread handle, so a suspended process can only be resumed as a whole
var ntResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

type Process struct {
	cmd *exec.Cmd
	rec Record

	mu  sync.Mutex
	job windows.Handle
}

func hide(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

func StartWith(cmd *exec.Cmd, _ StartOpts) (*Process, error) {
	return Start(cmd)
}

func Start(cmd *exec.Cmd) (*Process, error) {
	hide(cmd)
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP

	h, err := newJob()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}

	start, err := enter(h, cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = windows.CloseHandle(h)
		return nil, err
	}

	return &Process{cmd: cmd, rec: Record{PID: cmd.Process.Pid, Start: start}, job: h}, nil
}

func newJob() (windows.Handle, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}

	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	_, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("set job object limits: %w", err)
	}
	return h, nil
}

func enter(job windows.Handle, pid int) (uint64, error) {
	access := uint32(windows.PROCESS_SET_QUOTA | windows.PROCESS_TERMINATE | windows.PROCESS_SUSPEND_RESUME |
		windows.PROCESS_QUERY_LIMITED_INFORMATION)
	ph, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return 0, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(ph) }()

	if err := windows.AssignProcessToJobObject(job, ph); err != nil {
		return 0, fmt.Errorf("assign process %d to its job: %w", pid, err)
	}

	start, err := created(ph)
	if err != nil {
		return 0, err
	}

	if status, _, _ := ntResumeProcess.Call(uintptr(ph)); status != 0 {
		return 0, fmt.Errorf("resume process %d: NTSTATUS 0x%x", pid, status)
	}
	return start, nil
}

func LimitRun() {}

func (p *Process) Freeze() ([]Member, error) { return nil, nil }

func (p *Process) Thaw() error { return nil }

func (p *Process) Contained() bool { return true }

func (p *Process) Stop(_ time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.job == 0 {
		return nil
	}

	err := windows.TerminateJobObject(p.job, 1)
	_ = windows.CloseHandle(p.job)
	p.job = 0
	if err != nil {
		return fmt.Errorf("terminate the job of %d: %w", p.rec.PID, err)
	}
	return nil
}

func BootID() string { return "" }

func SameBoot(string) bool { return false }

func Reap(rec Record) (int, error) {
	ph, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE,
		false, uint32(rec.PID))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open process %d: %w", rec.PID, err)
	}
	defer func() { _ = windows.CloseHandle(ph) }()

	if exited(ph) {
		return 0, nil
	}
	if start, err := created(ph); err != nil || start != rec.Start {
		return 0, err
	}

	if err := windows.TerminateProcess(ph, 1); err != nil {
		return 0, fmt.Errorf("terminate process %d: %w", rec.PID, err)
	}
	_, _ = windows.WaitForSingleObject(ph, 1000)
	return 1, nil
}

func Identity(pid int) (uint64, error) {
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return 0, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(ph) }()
	if exited(ph) {
		return 0, errGone
	}
	return created(ph)
}

func created(ph windows.Handle) (uint64, error) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(ph, &creation, &exit, &kernel, &user); err != nil {
		return 0, fmt.Errorf("read process times: %w", err)
	}
	return uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime), nil
}

func exited(ph windows.Handle) bool {
	ev, err := windows.WaitForSingleObject(ph, 0)
	return err == nil && ev == windows.WAIT_OBJECT_0
}
