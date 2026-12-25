package cli

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSafeName(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 150) + ".pdf"
	tests := []struct {
		name, title, fallback, want string
	}{
		{name: "plain", title: "report.pdf", want: "report.pdf"},
		{name: "dotfile", title: ".envrc", want: "envrc"},
		{name: "traversal", title: "../x", want: "_x"},
		{name: "separators and windows forbidden", title: `a/b\c:d<e>f"g|h?i*j`, want: "a_b_c_d_e_f_g_h_i_j"},
		{name: "control", title: "a\x1b[2Jb\nc", want: "a_[2Jb_c"},
		{name: "bidi override", title: "invoice\u202efdp.exe", want: "invoice_fdp.exe"},
		{name: "zero width space", title: "a\u200bb", want: "a_b"},
		{name: "leading and trailing spaces and dots", title: " . .notes. .", want: "notes"},
		{name: "empty", title: "", want: "itm_1"},
		{name: "dotdot", title: "..", want: "itm_1"},
		{name: "traversal id", fallback: "../../.config/x", want: "_.._.config_x"},
		{name: "empty id", fallback: "..", want: "item"},
		{name: "long keeps extension", title: long, want: strings.Repeat("é", 98) + ".pdf"},
		{name: "long cuts at a rune start", title: "a" + long, want: "a" + strings.Repeat("é", 97) + ".pdf"},
		{name: "long extension", title: "a." + strings.Repeat("x", 300), want: "a." + strings.Repeat("x", 198)},
		{name: "truncation trims a trailing dot", title: strings.Repeat("a", 199) + "." + strings.Repeat("x", 300),
			want: strings.Repeat("a", 199)},
		{name: "invalid utf8", title: "a\xffb", want: "a_b"},
		{name: "reserved device", title: "con.txt", want: "_con.txt"},
		{name: "reserved after truncation", title: "CON" + strings.Repeat(" ", 300) + "x", want: "_CON"},
		{name: "reserved and long", title: "CON." + strings.Repeat("x", 150) + "." + strings.Repeat("y", 60),
			want: "_CON." + strings.Repeat("x", 134) + "." + strings.Repeat("y", 60)},
		{name: "not reserved", title: "console.txt", want: "console.txt"},
		{name: "agent loads it", title: "CLAUDE.md", want: "_CLAUDE.md"},
		{name: "agent loads it in any case", title: "claude.MD", want: "_claude.MD"},
		{name: "leading dash", title: "-rf", want: "_-rf"},
		{name: "tool name with extension", title: "CLAUDE.md.pdf", want: "CLAUDE.md.pdf"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fallback := tc.fallback
			if fallback == "" {
				fallback = "itm_1"
			}
			got := safeName(tc.title, fallback)
			assert.Equal(t, tc.want, got)
			assert.LessOrEqual(t, len(got), maxNameBytes)
		})
	}
}

func TestSaveTo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "a.txt")

	require.NoError(t, saveTo(dest, false, strings.NewReader("one")))
	assertFile(t, dest, "one")

	err := saveTo(dest, false, strings.NewReader("two"))
	exists, ok := errors.AsType[*existsError](err)
	require.True(t, ok, "want existsError, got %v", err)
	assert.True(t, strings.HasSuffix(exists.Error(), "already exists"))
	assertFile(t, dest, "one")

	require.NoError(t, saveTo(dest, true, strings.NewReader("two")))
	assertFile(t, dest, "two")

	err = saveTo(dest, true, iotest.ErrReader(errors.New("network gone")))
	require.ErrorContains(t, err, "network gone")
	assertFile(t, dest, "two")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)

	err = saveTo(filepath.Join(dir, "missing", "b.txt"), false, strings.NewReader("x"))
	require.ErrorContains(t, err, "create")
}

func TestSaveTo_appearsDuringDownload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "a.txt")
	r := io.MultiReader(strings.NewReader("new"), readerFunc(func([]byte) (int, error) {
		require.NoError(t, os.WriteFile(dest, []byte("other"), 0o600))
		return 0, io.EOF
	}))

	err := saveTo(dest, false, r)
	exists, ok := errors.AsType[*existsError](err)
	require.True(t, ok, "want existsError, got %v", err)
	assert.True(t, strings.HasSuffix(exists.Error(), "already exists"))
	assertFile(t, dest, "other")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestSaveTo_existingPartFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	dest := filepath.Join(dir, "a.txt")
	require.NoError(t, os.Symlink(target, dest+".part"))

	require.NoError(t, saveTo(dest, false, strings.NewReader("new")))
	assertFile(t, dest, "new")
	assertFile(t, target, "keep")
	if runtime.GOOS == "windows" {
		return
	}
	ref, err := os.OpenFile(filepath.Join(dir, "ref"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	require.NoError(t, err)
	require.NoError(t, ref.Close())
	want, err := os.Stat(ref.Name())
	require.NoError(t, err)
	fi, err := os.Stat(dest)
	require.NoError(t, err)
	assert.Equal(t, want.Mode().Perm(), fi.Mode().Perm())
}

func TestSaveTo_umask(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no umask on Windows")
	}
	if dir := os.Getenv("DESKLET_TEST_UMASK_DIR"); dir != "" {
		require.NoError(t, saveTo(filepath.Join(dir, "secret.pdf"), false, strings.NewReader("x")))
		return
	}

	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", `umask 077 && exec "$0" -test.run='^TestSaveTo_umask$'`, os.Args[0])
	cmd.Env = append(os.Environ(), "DESKLET_TEST_UMASK_DIR="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	fi, err := os.Stat(filepath.Join(dir, "secret.pdf"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

func TestDestFor(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	wd, err := os.Getwd()
	require.NoError(t, err)

	tests := []struct {
		name, output, want string
	}{
		{name: "cwd", output: "", want: filepath.Join(wd, "n.txt")},
		{name: "existing dir", output: dir, want: filepath.Join(dir, "n.txt")},
		{
			name: "trailing separator", output: filepath.Join(dir, "new") + string(filepath.Separator),
			want: filepath.Join(dir, "new", "n.txt"),
		},
		{name: "file path", output: filepath.Join(dir, "out.bin"), want: filepath.Join(dir, "out.bin")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := destFor(tc.output, "n.txt")
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestUniqueIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	got, err := uniqueIn(dir, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "a.txt"), got)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a (2).txt"), nil, 0o600))
	got, err = uniqueIn(dir, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "a (3).txt"), got)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), nil, 0o600))
	got, err = uniqueIn(dir, "README")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "README (2)"), got)
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}
