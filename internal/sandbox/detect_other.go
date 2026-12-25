//go:build !darwin && !linux

package sandbox

import (
	"context"
	"os/exec"
	"runtime"
)

func Available(context.Context) error {
	if runtime.GOOS == "windows" {
		return &UnavailableError{Reason: "Windows has no sandbox for agents", Fix: "use WSL 2"}
	}
	return &UnavailableError{Reason: runtime.GOOS + " has no sandbox for agents"}
}

func Wrap(*exec.Cmd, Policy) error {
	return Available(context.Background())
}
