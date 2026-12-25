package gitops

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestGit_SignIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh-add is a shell script")
	}

	tests := []struct {
		name   string
		sock   string
		exit   int
		helper bool
		want   SignIn
	}{
		{name: "no socket never asks ssh-add", exit: 0, want: SignIn{Agent: AgentMissing}},
		{name: "an agent with keys", sock: "/tmp/agent.sock", exit: 0, want: SignIn{Agent: AgentReady}},
		{name: "an agent with no keys", sock: "/tmp/agent.sock", exit: 1, want: SignIn{Agent: AgentNoKeys}},
		{name: "a socket nobody answers", sock: "/tmp/agent.sock", exit: 2, want: SignIn{Agent: AgentUnreachable}},
		{name: "a credential helper without an agent", helper: true, want: SignIn{Agent: AgentMissing, Helper: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gittest.Env(t)
			if tt.helper {
				gittest.Run(t, t.TempDir(), "config", "--global", "credential.https://example.com.helper", "store")
			}

			git, err := exec.LookPath("git")
			require.NoError(t, err)
			bin := t.TempDir()
			require.NoError(t, os.Symlink(git, filepath.Join(bin, "git")))
			script := fmt.Sprintf("#!/bin/sh\n[ \"$SSH_AUTH_SOCK\" = %q ] || exit 2\nexit %d\n", tt.sock, tt.exit)
			require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh-add"), []byte(script), 0o700))
			t.Setenv("PATH", bin)

			assert.Equal(t, tt.want, New(Opts{}).SignIn(t.Context(), tt.sock))
		})
	}
}

func TestSupported(t *testing.T) {
	for v, want := range map[string]bool{"2.43.0": true, "2.47.1.windows.1": true, "3.0": true, "2.42.2": false,
		"1.99": false, "2": false, "": false} {
		assert.Equal(t, want, Supported(v), v)
	}
}
