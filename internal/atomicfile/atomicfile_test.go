package atomicfile

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWrite_readerHoldingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	require.NoError(t, Write(path, []byte("0")))

	done := make(chan struct{})
	readErrs := make(chan error, 1)
	go func() {
		defer close(readErrs)
		for {
			select {
			case <-done:
				return
			default:
			}
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			time.Sleep(time.Millisecond)
			_ = f.Close()

			if _, err := Read(path); err != nil {
				readErrs <- err
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	for i := range 100 {
		require.NoError(t, Write(path, []byte(strconv.Itoa(i))))
	}
	close(done)
	require.NoError(t, <-readErrs)

	got, err := Read(path)
	require.NoError(t, err)
	assert.Equal(t, "99", string(got))
}

func TestPending_Commit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	require.NoError(t, Write(path, []byte("old")))

	var synced []string
	orig := syncDir
	syncDir = func(d string) error {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "new", string(got), "the directory is synced after the rename")
		synced = append(synced, d)
		return nil
	}
	t.Cleanup(func() { syncDir = orig })

	require.NoError(t, Write(path, []byte("new")))
	assert.Equal(t, []string{dir}, synced)
}
