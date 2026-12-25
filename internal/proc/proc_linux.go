package proc

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func setDeathSignal(attr *syscall.SysProcAttr) {
	attr.Pdeathsig = syscall.SIGKILL
}

func processSlots(hard uint64) uint64 {
	if hard != unix.RLIM_INFINITY {
		return hard
	}
	raw, err := os.ReadFile("/proc/sys/kernel/threads-max")
	if err != nil {
		return 0
	}
	n, err := strconv.ParseUint(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func BootID() string {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(id))
}

const procRoot = "/proc"

func procs() ([]info, error) {
	return procsIn(procRoot)
}

func procsIn(root string) ([]info, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}

	out := make([]info, 0, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		p, err := lookupIn(root, pid)
		if errors.Is(err, errGone) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read process %d: %w", pid, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func lookup(pid int) (info, error) {
	return lookupIn(procRoot, pid)
}

func lookupIn(root string, pid int) (info, error) {
	data, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if os.IsNotExist(err) || errors.Is(err, unix.ESRCH) {
		return info{}, errGone
	}
	if err != nil {
		return info{}, err
	}
	return parseStat(pid, data)
}

// the command name in parentheses may hold spaces and parentheses, so fields count from the last ')'
func parseStat(pid int, data []byte) (info, error) {
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return info{}, fmt.Errorf("parse /proc/%d/stat", pid)
	}

	f := bytes.Fields(data[end+1:])
	if len(f) < 20 {
		return info{}, fmt.Errorf("parse /proc/%d/stat", pid)
	}

	ppid, err1 := strconv.Atoi(string(f[1]))
	pgid, err2 := strconv.Atoi(string(f[2]))
	start, err3 := strconv.ParseUint(string(f[19]), 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return info{}, fmt.Errorf("parse /proc/%d/stat", pid)
	}

	state := f[0][0]
	return info{pid: pid, ppid: ppid, pgid: pgid, start: start, zombie: state == 'Z' || state == 'X',
		stopped: state == 'T' || state == 't'}, nil
}
