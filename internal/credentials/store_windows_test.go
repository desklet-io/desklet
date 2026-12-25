package credentials

import (
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestStore_Save_ownerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	require.NoError(t, NewStore(dir).Save(Credentials{AccessToken: "at"}))

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	require.NoError(t, err)
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	require.NoError(t, err)

	for _, p := range []string{dir, filepath.Join(dir, "credentials.json")} {
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		require.NoError(t, err)
		if p == dir {
			assert.Regexp(t, `^D:P`, sd.String())
		}

		dacl, _, err := sd.DACL()
		require.NoError(t, err)
		require.NotZero(t, dacl.AceCount, sd.String())
		for i := range uint32(dacl.AceCount) {
			var ace *windows.ACCESS_ALLOWED_ACE
			require.NoError(t, windows.GetAce(dacl, i, &ace))
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			assert.True(t, sid.Equals(user.User.Sid) || sid.Equals(system), "%s grants access to %s: %s", p, sid, sd)
		}
	}
}
