package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetected_pnpmShim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("protection runs only on macOS and Linux")
	}

	tests := []struct {
		name    string
		mode    os.FileMode
		shim    func(target string) string
		program string
		roots   []string
	}{
		{name: "the program's package and the packages it links to", mode: 0o755,
			shim:    func(target string) string { return "#!/bin/sh\nexec node x\n# cmd-shim-target=" + target + "\n" },
			program: "links/codex/1/node_modules/@openai/codex/bin/codex.js",
			roots:   []string{"bin", "links/codex/1", "links/native/1", "links/deep/1"}},
		{name: "a script without the mark", mode: 0o755,
			shim: func(target string) string { return "#!/bin/sh\nexec " + target + "\n" }, program: "bin/codex", roots: []string{"bin"}},
		{name: "a target that cannot run", mode: 0o644,
			shim:    func(target string) string { return "#!/bin/sh\n# cmd-shim-target=" + target + "\n" },
			program: "bin/codex", roots: []string{"bin"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			t.Setenv("HOME", home)
			at := func(rel string) string { return filepath.Join(home, "pnpm", filepath.FromSlash(rel)) }
			write := func(path, text string, mode os.FileMode) {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(text), mode))
			}
			link := func(target, path string) {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.Symlink(target, path))
			}

			write(at("links/codex/1/node_modules/@openai/codex/bin/codex.js"), "#!/usr/bin/env node\n", tt.mode)
			write(at("links/native/1/node_modules/native/codex"), "", 0o755)
			write(at("links/deep/1/node_modules/deep/index.js"), "", 0o644)
			write(at("links/other/1/node_modules/other/index.js"), "", 0o644)
			write(filepath.Join(home, "work", "own", "index.js"), "", 0o644)
			write(filepath.Join(home, ".ssh", "node_modules", "key", "id"), "", 0o600)
			link(at("links/native/1/node_modules/native"), at("links/codex/1/node_modules/@openai/codex-native"))
			link(at("links/deep/1/node_modules/deep"), at("links/native/1/node_modules/deep"))
			link(at("links/codex/1/node_modules/@openai/codex"), at("links/deep/1/node_modules/codex"))
			link(filepath.Join(home, "work", "own"), at("links/codex/1/node_modules/own"))
			link(filepath.Join(home, ".ssh", "node_modules", "key"), at("links/codex/1/node_modules/key"))
			link(at("links/codex/1/node_modules/@openai/codex"), at("global/node_modules/@openai/codex"))
			write(at("bin/codex"), tt.shim(at("global/node_modules/@openai/codex/bin/codex.js")), 0o755)

			d := Detected{Spec: claudeSpec(), Program: at("bin/codex"), Launch: []string{at("bin/codex")}}
			var want []string
			for _, r := range tt.roots {
				want = append(want, at(r))
			}
			assert.ElementsMatch(t, want, d.ReadPaths())

			viaPath := Detected{Program: at("own/claude"), adapter: at("bin/codex")}
			assert.ElementsMatch(t, append(want, at("own")), viaPath.ReadPaths(), "an adapter from the PATH opens the same folders")

			cmd, err := d.ProtectedCommand(Protected{Home: "/h", Temp: "/t"})
			require.NoError(t, err)
			assert.Equal(t, at(tt.program), cmd.Path)
			assert.Contains(t, cmd.Env, "CLAUDE_CODE_EXECUTABLE="+at(tt.program))
		})
	}
}
