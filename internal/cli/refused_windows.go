package cli

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

func connRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, windows.WSAECONNREFUSED)
}
