//go:build !windows

package hoststate

import "syscall"

const noFollow = syscall.O_NOFOLLOW
