package cli

import (
	"bytes"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionCommand_Execute(t *testing.T) {
	t.Parallel()
	platform := runtime.GOOS + "/" + runtime.GOARCH
	vcs := func(modified string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{GoVersion: "go1.26.1", Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "1795592abcdef0123456789"},
				{Key: "vcs.time", Value: "2026-11-21T10:00:00Z"},
				{Key: "vcs.modified", Value: modified},
			}}, true
		}
	}
	noInfo := func() (*debug.BuildInfo, bool) { return nil, false }

	tests := []struct {
		name      string
		buildInfo func() (*debug.BuildInfo, bool)
		json      bool
		want      string
	}{
		{name: "vcs human", buildInfo: vcs("false"),
			want: "desklet v1.2.3\ncommit 1795592abcde (2026-11-21), go1.26.1, " + platform + "\n"},
		{name: "vcs json", buildInfo: vcs("false"), json: true,
			want: `{"schemaVersion":1,"version":"v1.2.3","commit":"1795592abcdef0123456789","commitTime":"2026-11-21T10:00:00Z",` +
				`"go":"go1.26.1","os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `"}`},
		{name: "modified human", buildInfo: vcs("true"),
			want: "desklet v1.2.3\ncommit 1795592abcde (2026-11-21, modified), go1.26.1, " + platform + "\n"},
		{name: "no build info human", buildInfo: noInfo, want: "desklet v1.2.3\n" + platform + "\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			cmd := &VersionCommand{buildInfo: tc.buildInfo}
			cmd.SetCommon(Common{Ctx: t.Context(), Stdout: &stdout, Stderr: &bytes.Buffer{}, Version: "v1.2.3", JSON: tc.json})
			require.NoError(t, cmd.Execute(nil))
			if tc.json {
				assert.JSONEq(t, tc.want, stdout.String())
				return
			}
			assert.Equal(t, tc.want, stdout.String())
		})
	}
}
