package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestMarkDownloaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.zip")
	require.NoError(t, os.WriteFile(path, []byte("zip"), 0o600))
	require.NoError(t, markDownloaded(path))

	buf := make([]byte, 128)
	n, err := unix.Getxattr(path, "com.apple.quarantine", buf)
	require.NoError(t, err)
	assert.Regexp(t, `^0081;[0-9a-f]{8};desklet;$`, string(buf[:n]))
}
