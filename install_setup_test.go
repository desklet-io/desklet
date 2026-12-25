//go:build darwin || linux

package desklet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/cli/ptytest"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const (
	setupStub = `case "$1" in
help) echo "--full-access" ;;
setup) read -r answer; echo "ran $0 $* and read $answer"; exit "${FAKE_SETUP_EXIT:-0}" ;;
esac
`
	oldStub = "exit 2\n"
	// knows setup, but not --full-access
	firstStub = `case "$1" in
help) exit 0 ;;
setup) read -r answer; echo "ran $0 $* and read $answer" ;;
esac
`
	noURL = "https://127.0.0.1:1"
)

func setupRelease(t *testing.T) *fakeRelease {
	t.Helper()
	f := newFakeRelease(t, "1.2.3")
	for name := range f.files {
		f.files[name] = stubArchive(t, "#!/bin/sh\n"+setupStub)
		sum := sha256.Sum256(f.files[name])
		f.checksums = hex.EncodeToString(sum[:]) + "  " + name + "\n"
	}
	return f
}

func TestInstall_setup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		onPath   string
		inDir    string
		version  string
		exit     string
		download bool
	}{
		{name: "a fresh computer", args: []string{"setup", "claude-code"}, download: true},
		{name: "no program", args: []string{"setup"}, download: true},
		{name: "a failed setup keeps its exit code", args: []string{"setup", "codex"}, exit: "3", download: true},
		{name: "a desklet on PATH that knows setup", args: []string{"setup", "codex"}, onPath: setupStub},
		{name: "a desklet from an earlier run, not on PATH", args: []string{"setup", "codex"}, inDir: setupStub},
		{name: "an older desklet without setup", args: []string{"setup", "codex"}, onPath: oldStub, download: true},
		{name: "full access", args: []string{"setup", "codex", "--full-access"}, onPath: setupStub},
		{name: "a desklet that knows setup without full access", args: []string{"setup", "codex"}, onPath: firstStub},
		{name: "full access needs a desklet that knows it", args: []string{"setup", "codex", "--full-access"}, onPath: firstStub,
			download: true},
		{name: "a version asked for by name", args: []string{"setup", "codex"}, onPath: setupStub, version: "1.2.3", download: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "with a space", "bin")
			pathDir, tmp := t.TempDir(), t.TempDir()
			want := filepath.Join(dir, "desklet")
			if tt.onPath != "" {
				fakeTool(t, pathDir, "desklet", tt.onPath)
			}
			if tt.inDir != "" {
				require.NoError(t, os.MkdirAll(dir, 0o755))
				fakeTool(t, dir, "desklet", tt.inDir)
			}
			url := noURL
			if tt.download {
				url = setupRelease(t).serve(t)
			} else if tt.onPath != "" {
				want = filepath.Join(pathDir, "desklet")
			}

			keyboard, tty := ptytest.Open(t)
			_, err := keyboard.WriteString("yes\n")
			require.NoError(t, err)
			cmd := installCmd(t, tt.args, url, tt.version, dir, installPath(t, pathDir), "TMPDIR="+tmp, "FAKE_SETUP_EXIT="+tt.exit)
			var stdout bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, tty
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 2}
			go func() { _, _ = io.Copy(io.Discard, keyboard) }()

			err = cmd.Run()
			out := stdout.String()

			if tt.exit == "" {
				require.NoError(t, err, out)
			} else {
				require.Error(t, err)
				assert.Equal(t, 3, cmd.ProcessState.ExitCode())
			}
			ran := "ran " + want + " " + strings.Join(tt.args, " ") + " and read yes\n"
			_, after, found := strings.Cut(out, ran)
			require.True(t, found, out)
			assert.Equal(t, tt.download, strings.Contains(out, "Downloading"))
			assert.NotContains(t, out, "Next steps")
			assert.Equal(t, filepath.Dir(want) == dir, strings.Contains(after, "export PATH="), "the PATH advice comes last")

			left, err := os.ReadDir(tmp)
			require.NoError(t, err)
			assert.Empty(t, left)
		})
	}
}

func TestInstall_setupWithoutTerminal(t *testing.T) {
	t.Parallel()

	for _, spec := range runtimes.Builtin() {
		t.Run(spec.ID, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "with a space")

			cmd := installCmd(t, []string{"setup", spec.ID}, setupRelease(t).serve(t), "", dir)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			raw, err := cmd.CombinedOutput()
			out := string(raw)

			require.NoError(t, err, out)
			assert.FileExists(t, filepath.Join(dir, "desklet"))
			assert.Contains(t, out, `"`+dir+`/desklet" setup `+spec.ID+"\n")
			assert.NotContains(t, out, "ran ")
			assert.NotContains(t, out, "Next steps")
		})
	}
}

func TestInstall_refusedArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "another command", args: []string{"login"}, want: "unknown argument 'login'"},
		{name: "an unknown program", args: []string{"setup", "cursor"}, want: "unknown program 'cursor'"},
		{name: "an option", args: []string{"setup", "--server=https://evil.example"}, want: "unknown program"},
		{name: "two programs", args: []string{"setup", "codex", "gemini"}, want: "setup takes one program"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "bin")

			out, err := installCmd(t, tt.args, setupRelease(t).serve(t), "", dir).CombinedOutput()

			require.Error(t, err)
			assert.Contains(t, string(out), tt.want)
			assert.NoFileExists(t, filepath.Join(dir, "desklet"))
		})
	}
}
