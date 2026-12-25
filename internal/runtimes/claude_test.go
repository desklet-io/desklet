package runtimes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaudePermissions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		existing string
		keep     map[string]any
		allow    []any
	}{
		{name: "no file", allow: []any{"mcp__desklet"}},
		{name: "a login rewrote the file without the settings", existing: `{"theme":"dark","permissions":{"allow":["Read"]}}`,
			keep: map[string]any{"theme": "dark"}, allow: []any{"Read", "mcp__desklet"}},
		{name: "both already there",
			existing: `{"permissions":{"disableBypassPermissionsMode":"disable","allow":["mcp__desklet"]}}`,
			allow:    []any{"mcp__desklet"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "settings.json")
			if tt.existing != "" {
				require.NoError(t, os.WriteFile(path, []byte(tt.existing), 0o600))
			}

			require.NoError(t, claudePermissions(home, Prefs{}))

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var got map[string]any
			require.NoError(t, json.Unmarshal(data, &got))

			perms, _ := got["permissions"].(map[string]any)
			assert.Equal(t, "disable", perms["disableBypassPermissionsMode"])
			assert.Equal(t, tt.allow, perms["allow"])
			for k, v := range tt.keep {
				assert.Equal(t, v, got[k])
			}
		})
	}
}

func TestClaudeOwned_attribution(t *testing.T) {
	t.Parallel()

	var got struct {
		Attribution map[string]string `json:"attribution"`
	}
	require.NoError(t, json.Unmarshal(claudeOwned("http://127.0.0.1:1/model/x", "model", Prefs{})["settings.json"], &got))

	assert.Equal(t, map[string]string{"commit": "", "pr": ""}, got.Attribution,
		"a commit or pull request the agent writes never names the agent")
}

func TestClaudeOwned_permissions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		network string
		deny    []string
	}{
		{network: "model", deny: []string{"WebFetch"}},
		{network: "open"},
	}

	for _, tt := range tests {
		t.Run(tt.network, func(t *testing.T) {
			var got struct {
				Permissions struct {
					Allow []string `json:"allow"`
					Deny  []string `json:"deny"`
				} `json:"permissions"`
			}
			require.NoError(t, json.Unmarshal(claudeOwned("http://127.0.0.1:1/model/x", tt.network, Prefs{})["settings.json"], &got))

			assert.Equal(t, []string{"mcp__" + MCPServer}, got.Permissions.Allow)
			assert.Equal(t, tt.deny, got.Permissions.Deny, "web pages open through read_page, not the agent's own fetch")
		})
	}
}

func TestClaudeUserPrefs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		settings string
		want     Prefs
	}{
		{name: "the person's model and effort", settings: `{"model":"opus[1m]","effortLevel":"high","theme":"dark"}`,
			want: Prefs{Model: "opus[1m]", Effort: "high"}},
		{name: "values that are not short tokens are dropped",
			settings: `{"model":"opus; rm -rf ~","effortLevel":` + `"` + strings.Repeat("x", 65) + `"}`},
		{name: "a value of another type is dropped", settings: `{"model":42,"effortLevel":"low"}`, want: Prefs{Effort: "low"}},
		{name: "a file that is not JSON changes nothing", settings: `{`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.settings != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte(tt.settings), 0o600))
			}
			got := claudeUserPrefs([]string{"CLAUDE_CONFIG_DIR=" + dir})
			assert.Equal(t, tt.want, got)

			var owned map[string]any
			require.NoError(t, json.Unmarshal(claudeOwned("http://127.0.0.1:1/model/x", "model", got)["settings.json"], &owned))
			assert.Equal(t, tt.want.Model, asString(owned["model"]), "a protected run starts on the person's model")
			assert.Equal(t, tt.want.Effort, asString(owned["effortLevel"]))
		})
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func TestClaudePermissions_prefs(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	path := filepath.Join(home, "settings.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o600))

	require.NoError(t, claudePermissions(home, Prefs{Model: "opus", Effort: "high"}))
	var got map[string]any
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "opus", got["model"], "an unprotected run starts on the person's model")
	assert.Equal(t, "high", got["effortLevel"])

	require.NoError(t, claudePermissions(home, Prefs{}))
	got = nil
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &got))
	assert.NotContains(t, got, "model", "a model the person removed does not stay")
	assert.NotContains(t, got, "effortLevel")
	assert.Equal(t, "dark", got["theme"])
}

func TestClaudePermissions_invalidFile(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "settings.json"), []byte("{"), 0o600))

	assert.Error(t, claudePermissions(home, Prefs{}))
}

func TestClaudePermissions_file(t *testing.T) {
	t.Parallel()

	t.Run("a link at the path is refused and its target kept", func(t *testing.T) {
		home := t.TempDir()
		target := filepath.Join(t.TempDir(), "elsewhere.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"theme":"dark"}`), 0o600))
		require.NoError(t, os.Symlink(target, filepath.Join(home, "settings.json")))

		require.Error(t, claudePermissions(home, Prefs{}))

		data, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.JSONEq(t, `{"theme":"dark"}`, string(data))
	})

	t.Run("an unchanged file is not rewritten", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(home, "settings.json")
		require.NoError(t, claudePermissions(home, Prefs{}))
		before := openStat(t, path)

		require.NoError(t, claudePermissions(home, Prefs{}))

		assert.True(t, os.SameFile(before, openStat(t, path)))
	})

	t.Run("a change replaces the file whole", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(home, "settings.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o644))
		before := openStat(t, path)

		require.NoError(t, claudePermissions(home, Prefs{}))

		after := openStat(t, path)
		assert.False(t, os.SameFile(before, after))
		if runtime.GOOS != "windows" {
			assert.Equal(t, os.FileMode(0o600), after.Mode().Perm())
		}
		entries, err := os.ReadDir(home)
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})
}

// os.Stat on Windows reads the file id only when SameFile asks, by path, so both sides would see the new file
func openStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	info, err := f.Stat()
	require.NoError(t, err)
	return info
}
