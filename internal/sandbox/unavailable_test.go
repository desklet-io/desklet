package sandbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBwrapUnavailable(t *testing.T) {
	tests := []struct {
		name, stderr, restrict string
		want                   UnavailableError
	}{
		{name: "AppArmor user namespace restriction", restrict: "1\n",
			stderr: "bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted\n",
			want: UnavailableError{Reason: "AppArmor does not let bubblewrap create user namespaces", Fix: FixAppArmor,
				Commands: AppArmorCommands()}},
		{name: "user namespaces off without AppArmor", restrict: "0",
			stderr: "bwrap: setting up uid map: Permission denied",
			want:   UnavailableError{Reason: "this system does not allow user namespaces: bwrap: setting up uid map: Permission denied"}},
		{name: "anything else", stderr: "bwrap: execvp true: No such file or directory",
			want: UnavailableError{Reason: "bubblewrap does not run: bwrap: execvp true: No such file or directory"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, *bwrapUnavailable(tt.stderr, tt.restrict))
		})
	}

	assert.Equal(t, []string{`wsl --set-version "Debian" 2`}, wsl1("4.4.0-19041-Microsoft", "Debian").Commands)
	assert.Nil(t, wsl1("5.15.167.4-microsoft-standard-WSL2", "Debian"))

	fedora := bwrapMissing(func(program string) bool { return program == "dnf" })
	assert.Equal(t, []string{"sudo dnf install bubblewrap"}, fedora.Commands, "the command fits the system")
}
