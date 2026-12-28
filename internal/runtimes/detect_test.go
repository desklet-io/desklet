package runtimes

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestMain(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	switch name {
	case "claude", "codex", "gemini", "claude-agent-acp", "codex-acp", "node", "npm":
		// syscall.Exit skips the race runtime's exit sleep in every fake program
		syscall.Exit(fakeProgram(name, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeProgram(name string, args []string) int {
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(os.Args[0]), name+".version"))
	version := strings.TrimSpace(string(data))

	if name == "npm" && len(args) > 2 && args[0] == "ci" && args[1] == "--prefix" {
		return fakeNPMCi(args[2])
	}

	switch strings.Join(args, " ") {
	case "--version":
		if name == "node" {
			version = "v" + version
		}
		fmt.Println(name, version)
		return 0
	case "auth status --json":
		in := marker(os.Getenv("CLAUDE_CONFIG_DIR")) || os.Getenv("ANTHROPIC_API_KEY") != ""
		out, _ := json.Marshal(map[string]bool{"loggedIn": in})
		fmt.Println(string(out))
		if !in {
			return 1
		}
		return 0
	case "-c " + codexFileStore + " login status":
		if _, err := os.Stat(os.Getenv("CODEX_HOME")); err != nil || !marker(os.Getenv("CODEX_HOME")) {
			return 1
		}
		return 0
	}
	return 2
}

func fakeNPMCi(prefix string) int {
	data, err := os.ReadFile(filepath.Join(prefix, "package.json"))
	if err != nil {
		return 2
	}
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if json.Unmarshal(data, &manifest) != nil || len(manifest.Dependencies) != 1 {
		return 2
	}
	if _, err := os.Stat(filepath.Join(prefix, "package-lock.json")); err != nil {
		return 2
	}

	for pkg := range manifest.Dependencies {
		writeAdapter(prefix, pkg)
	}
	return 0
}

func writeAdapter(prefix, pkg string) {
	dir := filepath.Join(prefix, "node_modules", filepath.FromSlash(pkg))
	_ = os.MkdirAll(filepath.Join(dir, "dist"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "dist", "index.js"), nil, 0o600)
	manifest, _ := json.Marshal(map[string]any{"bin": map[string]string{filepath.Base(filepath.FromSlash(pkg)): "dist/index.js"}})
	_ = os.WriteFile(filepath.Join(dir, "package.json"), manifest, 0o600)
}

func marker(home string) bool {
	_, err := os.Stat(filepath.Join(home, "signed-in"))
	return home != "" && err == nil
}

func fakeBin(t *testing.T, dir, name, version string) {
	t.Helper()

	self, err := os.Executable()
	require.NoError(t, err)

	target := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		target += ".exe"
	}
	if err := os.Link(self, target); err != nil {
		data, err := os.ReadFile(self)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(target, data, 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".version"), []byte(version), 0o600))
}

func testEnv(path string, extra ...string) []string {
	return append([]string{"PATH=" + path, "HOME=" + path, "SystemRoot=" + os.Getenv("SystemRoot")}, extra...)
}

func TestDetect_launch(t *testing.T) {
	t.Parallel()

	claude := claudeSpec()
	tool := map[string]string{"claude": "2.1.305", "node": "22.3.0", "npm": "10.0.0"}
	with := func(extra map[string]string) map[string]string {
		out := maps.Clone(tool)
		maps.Copy(out, extra)
		return out
	}

	tests := []struct {
		name      string
		bins      map[string]string
		installed bool
		optIn     bool
		via       string
		launch    []string
		install   bool
		problem   string
	}{
		{
			name:      "a newer adapter on PATH loses to the pinned one",
			bins:      with(map[string]string{"claude-agent-acp": "0.94.1"}),
			installed: true,
			via:       ViaInstalled,
			launch:    []string{"node", "index.js"},
		},
		{
			name:    "a newer adapter on PATH still waits for the pinned install",
			bins:    with(map[string]string{"claude-agent-acp": "0.94.1"}),
			via:     ViaInstalled,
			install: true,
			problem: textInstalling,
		},
		{
			name:      "the developer opt-in takes the adapter from PATH",
			bins:      with(map[string]string{"claude-agent-acp": "0.94.1"}),
			installed: true,
			optIn:     true,
			via:       ViaPath,
			launch:    []string{"claude-agent-acp"},
		},
		{
			name:      "the opt-in skips an old adapter on PATH",
			bins:      with(map[string]string{"claude-agent-acp": "0.90.0"}),
			installed: true,
			optIn:     true,
			via:       ViaInstalled,
			launch:    []string{"node", "index.js"},
		},
		{
			name:    "node 20 cannot install the adapter",
			bins:    with(map[string]string{"node": "20.11.0", "claude-agent-acp": "0.94.1"}),
			problem: textNeedsNode,
		},
		{
			name:    "no npm cannot install the adapter",
			bins:    map[string]string{"claude": "2.1.305", "node": "22.3.0"},
			problem: textNeedsNode,
		},
		{
			name:    "old program refused",
			bins:    map[string]string{"claude": "2.1.200", "claude-agent-acp": "0.94.0"},
			problem: "Claude Code 2.1.200 is older than 2.1.303",
		},
		{
			name:    "program missing",
			bins:    map[string]string{"claude-agent-acp": "0.94.0"},
			problem: "Claude Code is not installed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bin, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			nodeBin := filepath.Join(bin, "node", "bin")
			require.NoError(t, os.MkdirAll(nodeBin, 0o755))
			for name, v := range tt.bins {
				if name == "node" {
					fakeBin(t, nodeBin, name, v)
				} else {
					fakeBin(t, bin, name, v)
				}
			}
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			if tt.installed {
				writeAdapter(AdapterDir(dir.Adapters(), *claude.Adapter), claude.Adapter.Package)
			}

			var extra []string
			if tt.optIn {
				extra = append(extra, envAdapterPath+"=1")
			}
			d := Detect(t.Context(), []Spec{claude}, dir, testEnv(bin+string(os.PathListSeparator)+nodeBin, extra...))[0]

			assert.Equal(t, tt.problem, d.Problem)
			assert.Equal(t, tt.install, d.NeedsInstall)
			_, ok := d.Report(false)
			assert.Equal(t, tt.problem == "" || tt.install, ok)
			assert.Equal(t, tt.via, d.Via)
			if tt.problem != "" {
				assert.False(t, d.Runnable())
				return
			}

			names := make([]string, 0, len(d.Launch))
			for _, a := range d.Launch {
				names = append(names, strings.TrimSuffix(filepath.Base(a), ".exe"))
			}
			assert.Equal(t, tt.launch, names)
			programDir, err := filepath.EvalSymlinks(filepath.Dir(d.Program))
			require.NoError(t, err)
			assert.Contains(t, d.ReadPaths(), programDir)
			assert.Contains(t, d.ReadPaths(), filepath.Dir(nodeBin))
			adapterRoot := installRoot(d.Launch[len(d.Launch)-1])
			assert.Equal(t, adapterRoot, installRoot(d.adapter))
			if adapterRoot != programDir {
				assert.Contains(t, d.ReadPaths(), adapterRoot)
			}

			cmd, err := d.Command("/h", "/tmp/run")
			require.NoError(t, err)
			assert.Contains(t, cmd.Env, "CLAUDE_CODE_EXECUTABLE="+d.Program)
			assert.Contains(t, cmd.Env, "TMPDIR=/tmp/run")
		})
	}
}

func TestDetect_signedIn(t *testing.T) {
	t.Parallel()

	specs := Builtin()
	byID := func(id string) Spec {
		i := slices.IndexFunc(specs, func(s Spec) bool { return s.ID == id })
		require.GreaterOrEqual(t, i, 0)
		return specs[i]
	}

	tests := []struct {
		name   string
		id     string
		bins   map[string]string
		marker string
		env    []string
		want   bool
	}{
		{name: "claude signed in", id: "claude-code", bins: map[string]string{"claude": "2.1.305"}, marker: "signed-in", want: true},
		{name: "claude API key in the host env does not count", id: "claude-code", bins: map[string]string{"claude": "2.1.305"},
			env: []string{"ANTHROPIC_API_KEY=sk-test"}},
		{name: "codex signed in", id: "codex", bins: map[string]string{"codex": "0.163.0"}, marker: "signed-in", want: true},
		{name: "codex signed out", id: "codex", bins: map[string]string{"codex": "0.163.0"}},
		{name: "gemini signed in", id: "gemini", bins: map[string]string{"gemini": "0.65.0"}, marker: ".gemini/oauth_creds.json",
			want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			for name, v := range tt.bins {
				fakeBin(t, bin, name, v)
			}
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			home, err := dir.RuntimeHome(tt.id)
			require.NoError(t, err)
			if tt.marker != "" {
				path := filepath.Join(home, filepath.FromSlash(tt.marker))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, nil, 0o600))
			}

			d := Detect(t.Context(), []Spec{byID(tt.id)}, dir, testEnv(bin, tt.env...))[0]

			assert.DirExists(t, home)
			assert.NotEmpty(t, d.Version)
			assert.Equal(t, tt.want, d.SignedIn)
		})
	}
}

func TestDetected_ReadPaths(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	at := func(rel string) string { return filepath.Join(home, filepath.FromSlash(rel)) }

	tests := []struct {
		name string
		d    Detected
		want []string
	}{
		{name: "an install root outside the home is kept",
			d:    Detected{Program: at("tools/claude/bin/claude"), node: at(".nvm/v22/bin/node")},
			want: []string{at("tools/claude/bin"), at(".nvm/v22")}},
		{name: "a program in the home itself does not open the home",
			d: Detected{Program: at("claude"), adapter: at("node_modules/a/cli.js")}},
		{name: "a node prefix above a credentials folder is dropped",
			d: Detected{Program: at("tools/claude"), node: at(".local/bin/node")}, want: []string{at("tools")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.d.ReadPaths())
		})
	}
}

func TestProgramDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("WSL paths")
	}
	t.Parallel()

	got := programDirs("/home/me/.local/bin:/mnt/c/Users/me/AppData/Roaming/npm::bin:/mnt/c/Windows:/usr/bin")

	assert.Equal(t, []string{"/home/me/.local/bin", "/usr/bin"}, got, "a program installed only in Windows is not one of WSL")
}
