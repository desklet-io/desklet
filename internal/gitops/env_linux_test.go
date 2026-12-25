package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceSSHAuthSock(t *testing.T) {
	tests := []struct {
		name    string
		manager string
		want    string
	}{
		{name: "the manager's socket wins over the terminal's", manager: "echo PATH=/usr/bin; echo SSH_AUTH_SOCK=/run/svc.sock",
			want: "/run/svc.sock"},
		{name: "a manager without a socket hides the terminal's", manager: "echo PATH=/usr/bin", want: ""},
		{name: "no user manager falls back to the terminal's", manager: "exit 1", want: "/tmp/terminal.sock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			script := "#!/bin/sh\n[ \"$1 $2\" = \"--user show-environment\" ] || exit 2\n" + tt.manager + "\n"
			require.NoError(t, os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o700))
			t.Setenv("PATH", bin+":/usr/bin:/bin")
			t.Setenv("SSH_AUTH_SOCK", "/tmp/terminal.sock")

			assert.Equal(t, tt.want, ServiceSSHAuthSock(t.Context()))
		})
	}
}
