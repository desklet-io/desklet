package hoststate

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_UpdateConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	d, err := Open(root)
	require.NoError(t, err)
	_, err = d.UpdateConfig(t.Context(), func(c *Config) error {
		c.Name = "mac"
		return nil
	})
	require.NoError(t, err)

	var wg sync.WaitGroup
	for _, label := range []string{"a", "b"} {
		wg.Go(func() {
			other, err := Open(root)
			if !assert.NoError(t, err) {
				return
			}
			_, err = other.UpdateConfig(t.Context(), func(c *Config) error {
				c.Folders = append(c.Folders, Folder{Path: "~/" + label, Label: label})
				return nil
			})
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	c, err := d.LoadConfig()
	require.NoError(t, err)
	assert.Equal(t, 3, c.Revision)
	assert.Equal(t, "mac", c.Name)
	assert.Len(t, c.Folders, 2)
}

func TestDir_LoadConfig(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	c, err := d.LoadConfig()
	require.NoError(t, err)
	assert.Zero(t, c.Revision)

	path := filepath.Join(d.Root(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte("{nope"), 0o600))
	_, err = d.LoadConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
}

func TestDir_NewConnection(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	first, err := d.NewConnection()
	require.NoError(t, err)
	second, err := d.NewConnection()
	require.NoError(t, err)
	assert.NotEqual(t, first.Generation, second.Generation)

	got, err := d.LoadConnection()
	require.NoError(t, err)
	assert.Equal(t, second.Generation, got.Generation)
}
