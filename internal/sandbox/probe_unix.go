//go:build darwin || linux

package sandbox

import "golang.org/x/sys/unix"

func tiocsti(fd int) error {
	return unix.IoctlSetPointerInt(fd, unix.TIOCSTI, 0)
}
