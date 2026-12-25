package host

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPlatform_osVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "sw_vers", got: parseSwVers([]byte("27.0.1\n")), want: "macOS 27.0.1"},
		{name: "os-release quoted", got: parseOSRelease([]byte("NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 26.04 LTS\"\nID=ubuntu\n")),
			want: "Ubuntu 26.04 LTS"},
		{name: "os-release bare", got: parseOSRelease([]byte("ID=arch\nPRETTY_NAME=Arch\n")), want: "Arch"},
		{name: "os-release without a name", got: parseOSRelease([]byte("ID=x\n")), want: ""},
		{name: "Windows 11", got: windowsVersion(10, 0, 26100), want: "Windows 11 (10.0.26100)"},
		{name: "Windows 10", got: windowsVersion(10, 0, 19045), want: "Windows 10 (10.0.19045)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}
}
