//go:build !darwin

package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
)

func RunLeader(context.Context, *os.File, *os.File, *exec.Cmd) (int, error) {
	return 1, errors.ErrUnsupported
}
