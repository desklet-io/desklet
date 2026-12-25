//go:build !windows

package cli

import (
	"errors"
	"syscall"
)

func connRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}
