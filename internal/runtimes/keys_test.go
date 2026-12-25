package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestSpec_SaveKey(t *testing.T) {
	t.Parallel()

	codex := codexSpec()
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	_, err = codex.ModelKey(dir)(t.Context(), "")
	require.ErrorIs(t, err, ErrNoKey)
	require.Error(t, codex.SaveKey(dir, gateway.KeyOAuth, "tok"), "codex takes no setup token")

	require.NoError(t, codex.SaveKey(dir, gateway.KeyAPI, "sk-real"))
	got, err := codex.ModelKey(dir)(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, gateway.Key{Kind: gateway.KeyAPI, Value: "sk-real"}, got)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir.Root(), "runtimes", "codex", "key.json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	require.NoError(t, dir.RemoveKey(codex.ID))
	_, err = codex.ModelKey(dir)(t.Context(), "")
	assert.ErrorIs(t, err, ErrNoKey)
}

func TestSpec_KeyKindOf(t *testing.T) {
	t.Parallel()

	claude, codex := claudeSpec(), codexSpec()

	tests := []struct {
		name string
		spec Spec
		key  string
		want gateway.KeyKind
		err  string
	}{
		{name: "claude api key", spec: claude, key: "sk-ant-api03-abc", want: gateway.KeyAPI},
		{name: "claude setup token", spec: claude, key: "sk-ant-oat01-abc", want: gateway.KeyOAuth},
		{name: "openai key", spec: codex, key: "sk-proj-abc", want: gateway.KeyAPI},
		{name: "openai key for claude", spec: claude, key: "sk-proj-abc",
			err: "this is not a Claude Code key: a Claude Code key starts with sk-ant-api or sk-ant-oat"},
		{name: "a bare prefix", spec: codex, key: "sk-", err: "not a Codex key"},
		{name: "a space inside", spec: codex, key: "sk-abc def", err: "this Codex key has spaces or hidden characters"},
		{name: "a control character", spec: codex, key: "sk-abc\x1b", err: "this Codex key has spaces or hidden characters"},
		{name: "too long", spec: codex, key: "sk-" + strings.Repeat("a", maxKey), err: "longer than 1024 characters"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.spec.KeyKindOf(tc.key)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
