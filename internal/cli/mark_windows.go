package cli

import (
	"fmt"
	"os"
)

func markDownloaded(path string) error {
	if err := os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o600); err != nil {
		return fmt.Errorf("write zone identifier: %w", err)
	}
	return nil
}
