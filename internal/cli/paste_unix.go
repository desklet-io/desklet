//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

const ctrlD = 4

// readPasted takes a paste with line breaks as one answer: it ends at Enter followed by a quiet moment
func readPasted(ctx context.Context, f *os.File, out io.Writer, prompt string) (_ string, err error) {
	fd := int(f.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return "", fmt.Errorf("read the terminal settings: %w", err)
	}

	quiet := *saved
	quiet.Lflag &^= unix.ECHO | unix.ICANON
	quiet.Lflag |= unix.ISIG
	quiet.Iflag |= unix.ICRNL
	quiet.Cc[unix.VMIN], quiet.Cc[unix.VTIME] = 0, 3
	if err := unix.IoctlSetTermios(fd, setTermios, &quiet); err != nil {
		return "", fmt.Errorf("hide the input: %w", err)
	}
	defer func() {
		if rerr := errors.Join(flushInput(fd), unix.IoctlSetTermios(fd, setTermios, saved)); rerr != nil && err == nil {
			err = fmt.Errorf("restore the terminal: %w", rerr)
		}
	}()

	_, _ = io.WriteString(out, prompt)

	var got []byte
	buf := make([]byte, 1024)
	for {
		n, err := unix.Read(fd, buf)
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			return "", fmt.Errorf("read the terminal: %w", err)
		}

		if n > 0 {
			got = append(got, buf[:n]...)
			if bytes.IndexByte(got, ctrlD) >= 0 {
				return "", io.EOF
			}
			continue
		}
		if tail := got[len(bytes.TrimRight(got, " \t\n")):]; err == nil && bytes.IndexByte(tail, '\n') >= 0 {
			return string(got), nil
		}
	}
}
