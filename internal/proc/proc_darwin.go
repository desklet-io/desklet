package proc

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	stateStopped = 4
	stateZombie  = 5
)

func setDeathSignal(*syscall.SysProcAttr) {}

func processSlots(uint64) uint64 {
	perUser, err := unix.SysctlUint32("kern.maxprocperuid")
	if err != nil {
		return 0
	}
	return uint64(perUser)
}

func BootID() string {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return ""
	}
	return id
}

func procs() ([]info, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}

	out := make([]info, 0, len(all))
	for i := range all {
		out = append(out, fromKinfo(&all[i]))
	}
	return out, nil
}

func lookup(pid int) (info, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
		return info{}, errGone
	}
	if err != nil {
		return info{}, err
	}
	if int(k.Proc.P_pid) != pid {
		return info{}, errGone
	}
	return fromKinfo(k), nil
}

func fromKinfo(k *unix.KinfoProc) info {
	t := k.Proc.P_starttime
	return info{
		pid:     int(k.Proc.P_pid),
		ppid:    int(k.Eproc.Ppid),
		pgid:    int(k.Eproc.Pgid),
		start:   uint64(t.Sec)*1_000_000 + uint64(t.Usec),
		zombie:  k.Proc.P_stat == stateZombie,
		stopped: k.Proc.P_stat == stateStopped,
	}
}
