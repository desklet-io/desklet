package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const plistDisable = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>permissions</key><dict>
<key>disableBypassPermissionsMode</key><string>disable</string>
</dict></dict></plist>`

func TestBypassDisabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files map[string]string
		plist bool
		want  bool
	}{
		{name: "no policy", want: false},
		{name: "a policy that allows it", files: map[string]string{
			"managed/managed-settings.json": `{"permissions":{"defaultMode":"default"}}`}, want: false},
		{name: "the managed file disables it", files: map[string]string{
			"managed/managed-settings.json": `{"permissions":{"disableBypassPermissionsMode":"disable"}}`}, want: true},
		{name: "a drop-in disables it", files: map[string]string{
			"managed/managed-settings.json":         `{}`,
			"managed/managed-settings.d/10-it.json": `{"permissions":{"disableBypassPermissionsMode":"disable"}}`},
			want: true},
		{name: "an unreadable policy counts as disabling", files: map[string]string{
			"managed/managed-settings.json": `{not json`}, want: true},
		{name: "the person's managed preferences disable it", plist: true,
			files: map[string]string{"prefs/me/" + claudePrefs + ".plist": plistDisable}, want: true},
		{name: "the device's managed preferences disable it", plist: true,
			files: map[string]string{"prefs/" + claudePrefs + ".plist": plistDisable}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.plist && runtime.GOOS != "darwin" {
				t.Skip("managed preferences exist only on macOS")
			}
			root := t.TempDir()
			for name, body := range tt.files {
				path := filepath.Join(root, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			}

			files := claudePolicyFiles(filepath.Join(root, "managed"), filepath.Join(root, "prefs"), "me")
			assert.Equal(t, tt.want, bypassDisabled(t.Context(), files))
		})
	}
}
