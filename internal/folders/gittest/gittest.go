package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const globalConfig = "[commit]\n\tgpgsign = false\n[init]\n\tdefaultBranch = master\n[core]\n\tautocrlf = false\n"

var shared bool

func Env(t testing.TB) {
	t.Helper()

	global := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(global, []byte(globalConfig), 0o600))
	for _, kv := range environment(global) {
		t.Setenv(kv[0], kv[1])
	}
}

// Main sets the environment once for the test binary: t.Setenv in Repo would keep its tests from running in parallel
func Main(m *testing.M) {
	dir, err := os.MkdirTemp("", "gittest")
	if err != nil {
		panic(err)
	}
	global := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(global, []byte(globalConfig), 0o600); err != nil {
		panic(err)
	}
	for _, kv := range environment(global) {
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			panic(err)
		}
	}
	shared = true

	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func environment(global string) [][2]string {
	return [][2]string{
		{"GIT_CONFIG_GLOBAL", global},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.com"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.com"},
	}
}

func Run(t testing.TB, dir string, args ...string) string {
	t.Helper()

	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

func Repo(t testing.TB, commit bool) string {
	t.Helper()
	if !shared {
		Env(t)
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	Run(t, dir, "init", "-q")
	if commit {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600))
		Run(t, dir, "add", "README.md")
		Run(t, dir, "commit", "-q", "-m", "init")
	}
	return dir
}

func Write(t testing.TB, dir string, files map[string]string) {
	t.Helper()

	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))     //nolint:gosec // a test fixture
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644)) //nolint:gosec // a test fixture
	}
}

func Commit(t testing.TB, dir, message string) string {
	t.Helper()

	Run(t, dir, "add", "-A")
	Run(t, dir, "commit", "-q", "--allow-empty", "-m", message)
	return Run(t, dir, "rev-parse", "HEAD")
}

func RunStored(t testing.TB, dir, store string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(store, "objects"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

func Objects(t testing.TB, dir string) []string {
	t.Helper()

	out := Run(t, dir, "cat-file", "--batch-all-objects", "--batch-check=%(objectname) %(objecttype)")
	return strings.Fields(strings.ReplaceAll(out, " ", "_"))
}

// "mark" leaves the marker file wherever git runs it; "pointer" stands in for git-lfs
func Filters(t testing.TB, dir string) (marker string) {
	t.Helper()

	marker = filepath.Join(t.TempDir(), "filter-ran")
	touch := "touch '" + filepath.ToSlash(marker) + "'"
	Run(t, dir, "config", "filter.mark.clean", touch+"; cat")
	Run(t, dir, "config", "filter.mark.smudge", touch+"; cat")
	Run(t, dir, "config", "merge.mark.driver", touch+"; exit 1")
	Run(t, dir, "config", "filter.pointer.clean", "sed '/^pointer:/!s/^/pointer:/'")
	Run(t, dir, "config", "filter.pointer.smudge", "sed 's/^pointer://'")
	return marker
}
