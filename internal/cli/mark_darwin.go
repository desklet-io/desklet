package cli

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func markDownloaded(path string) error {
	value := fmt.Sprintf("0081;%08x;desklet;", time.Now().Unix())
	if err := unix.Setxattr(path, "com.apple.quarantine", []byte(value), 0); err != nil {
		return fmt.Errorf("set quarantine: %w", err)
	}
	return nil
}
