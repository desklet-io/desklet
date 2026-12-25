//go:build !darwin && !linux

package cli

import (
	"context"
	"io"
	"os"

	"golang.org/x/term"
)

func readPasted(_ context.Context, f *os.File, out io.Writer, prompt string) (string, error) {
	_, _ = io.WriteString(out, prompt)
	b, err := term.ReadPassword(int(f.Fd()))
	return string(b), err
}
