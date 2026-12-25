package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMarkDownloaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.zip")
	require.NoError(t, os.WriteFile(path, []byte("zip"), 0o600))
	require.NoError(t, markDownloaded(path))

	zone, err := os.ReadFile(path + ":Zone.Identifier")
	require.NoError(t, err)
	assert.Contains(t, string(zone), "ZoneId=3")
}
