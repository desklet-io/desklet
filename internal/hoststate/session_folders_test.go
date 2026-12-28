package hoststate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_SetSessionFolder(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, d.SetSessionFolder("moved", "/desks/tsk_1"))
	for i := range maxSessionFolders {
		require.NoError(t, d.SetSessionFolder(fmt.Sprintf("s%d", i), "/repo"))
		if i == 0 {
			require.NoError(t, d.SetSessionFolder("moved", "/project"))
		}
	}

	tests := []struct {
		name, session, want string
	}{
		{"a session keeps the last folder it worked in", "moved", "/project"},
		{"the oldest session falls off", "s0", ""},
		{"the newest session stays", fmt.Sprintf("s%d", maxSessionFolders-1), "/repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := d.SessionFolder(tt.session)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
