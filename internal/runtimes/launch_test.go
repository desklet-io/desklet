package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpec_Options(t *testing.T) {
	t.Parallel()

	claude, codex := claudeSpec(), codexSpec()

	tests := []struct {
		name      string
		spec      *Spec
		opts      map[string]any
		protected bool
		want      Options
		wantErr   bool
	}{
		{name: "mode, model and effort", opts: map[string]any{"mode": "plan", "model": "opus", "effort": "high"},
			want: Options{Mode: "plan", Model: "opus", Effort: "high"}},
		{name: "bypass accepted protected", opts: map[string]any{"mode": "bypassPermissions"}, protected: true,
			want: Options{Mode: "bypassPermissions"}},
		{name: "auto refused protected", opts: map[string]any{"mode": "auto"}, protected: true, wantErr: true},
		{name: "a model that is not text", opts: map[string]any{"model": 3}, wantErr: true},
		{name: "an effort that is not text", opts: map[string]any{"effort": 2}, wantErr: true},
		{name: "unknown keys ignored", opts: map[string]any{"fast": true, "speed": 2},
			want: Options{Ignored: []string{"fast", "speed"}}},
		{name: "computer access is known", opts: map[string]any{"access": "computer"}, want: Options{}},
		{name: "an unknown access", opts: map[string]any{"access": "folder"}, wantErr: true},
		{name: "codex keeps full access protected", spec: &codex, opts: map[string]any{"mode": "agent"}, protected: true,
			want: Options{Ignored: []string{"mode"}}},
		{name: "codex mode applied unprotected", spec: &codex, opts: map[string]any{"mode": "agent"},
			want: Options{Mode: "agent"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := claude
			if tt.spec != nil {
				spec = *tt.spec
			}
			got, err := spec.Options(tt.opts, tt.protected)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDetected_ProtectedCommand(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("protection runs only on macOS and Linux")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	target := filepath.Join(dir, "share", "claude", "versions", "2.1.305")
	link := filepath.Join(dir, "bin", "claude")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o755))
	require.NoError(t, os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.Symlink(target, link))

	d := Detected{Spec: claudeSpec(), Program: link, Launch: []string{link, "--acp"}}
	cmd, err := d.ProtectedCommand(Protected{Home: "/h", Temp: "/t"})
	require.NoError(t, err)

	assert.Equal(t, target, cmd.Path)
	assert.Contains(t, cmd.Env, "CLAUDE_CODE_EXECUTABLE="+target)
}
