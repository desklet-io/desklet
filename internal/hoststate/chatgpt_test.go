package hoststate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_SaveChatGPT(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(d.Root(), "runtimes", "codex", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"auth_mode":"chatgpt","OPENAI_API_KEY":null,
		"tokens":{"id_token":"i1","access_token":"a1","refresh_token":"r1","account_id":"acc",
		"oauth_provenance":{"issuer":"https://auth.openai.com"}},"last_refresh":"2026-01-01T00:00:00Z"}`), 0o600))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	next := ChatGPTTokens{IDToken: "i2", AccessToken: "a2", RefreshToken: "r2", AccountID: "acc"}
	require.NoError(t, d.SaveChatGPT("codex", next, now))

	got, ok, err := d.LoadChatGPT("codex")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, next, got)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var file map[string]any
	require.NoError(t, json.Unmarshal(data, &file))
	assert.Equal(t, "chatgpt", file["auth_mode"])
	assert.Contains(t, file, "OPENAI_API_KEY")
	assert.Equal(t, now.Format(time.RFC3339Nano), file["last_refresh"])
	assert.Equal(t, map[string]any{"issuer": "https://auth.openai.com"},
		file["tokens"].(map[string]any)["oauth_provenance"])

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestDir_LoadChatGPT(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		file string
		ok   bool
	}{
		{"no account", `{"tokens":{"id_token":"i","access_token":"a","refresh_token":"r"}}`, false},
		{"an API key only", `{"OPENAI_API_KEY":"sk-1"}`, false},
		{"no file", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := Open(t.TempDir())
			require.NoError(t, err)
			if tt.file != "" {
				path := filepath.Join(d.Root(), "runtimes", "codex", "auth.json")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, []byte(tt.file), 0o600))
			}

			_, ok, err := d.LoadChatGPT("codex")
			require.NoError(t, err)
			assert.Equal(t, tt.ok, ok)
		})
	}
}
