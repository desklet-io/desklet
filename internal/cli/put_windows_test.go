package cli

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestPutCommand_Execute_junction(t *testing.T) {
	keys := t.TempDir()
	writeFile(t, keys, "id_rsa", "secret")

	wd := t.TempDir()
	out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(wd, "keys"), keys).CombinedOutput()
	require.NoError(t, err, string(out))
	t.Chdir(wd)

	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	err = runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{filepath.Join("keys", "id_rsa")}}})
	require.ErrorContains(t, err, "a symlink to a file outside the current folder")
	assert.Empty(t, srv.Requests())
}
