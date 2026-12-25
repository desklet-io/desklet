package cli

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestGetCommand_Execute_noteAndLink(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	note := srv.AddItem(fakedesklet.Item{Title: "Plan \x1b[2J", Body: "line one\nline two"})
	link := srv.AddItem(fakedesklet.Item{Kind: "link", Title: "Docs", URL: new("https://example.com/docs")})

	tests := []struct {
		name, id, want string
	}{
		{name: "note", id: note.ID, want: "Plan [2J\n\nline one\nline two\n"},
		{name: "link", id: link.ID, want: "https://example.com/docs\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			require.NoError(t, runCmd(c, &GetCommand{Args: GetArgs{Item: tc.id}}))
			assert.Equal(t, tc.want, stdout(c))
			assert.Empty(t, stderr(c))
		})
	}

	t.Run("json", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = true
		require.NoError(t, runCmd(c, &GetCommand{Args: GetArgs{Item: note.ID}}))
		got := decodeGet(t, stdout(c))
		assert.Equal(t, note.ID, got.Item.ID)
		assert.Nil(t, got.SavedTo)
		assert.Contains(t, stdout(c), `"savedTo": null`)
		assert.Empty(t, stderr(c))
	})
}

func TestGetCommand_Execute_file(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	blob := []byte("%PDF-1.7 report")
	file := srv.AddItem(fakedesklet.Item{
		Title: "report.pdf", Blob: blob,
		File: &fakedesklet.File{Size: int64(len(blob)), MIME: "application/pdf"},
	})
	sneaky := srv.AddItem(fakedesklet.Item{Kind: "image", Title: "../.bashrc", Blob: []byte("png")})

	t.Run("to cwd", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = true
		require.NoError(t, runCmd(c, &GetCommand{Args: GetArgs{Item: file.ID}}))
		want, err := filepath.EvalSymlinks(filepath.Join(dir, "report.pdf"))
		require.NoError(t, err)
		assertFile(t, want, string(blob))
		got := decodeGet(t, stdout(c))
		require.NotNil(t, got.SavedTo)
		gotPath, err := filepath.EvalSymlinks(*got.SavedTo)
		require.NoError(t, err)
		assert.Equal(t, want, gotPath)
		assert.Equal(t, file.ID, got.Item.ID)
		assert.Empty(t, stderr(c))
	})

	t.Run("to a dir", func(t *testing.T) {
		dir := t.TempDir()
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Output: dir + "/", Args: GetArgs{Item: file.ID}}))
		want := filepath.Join(dir, "report.pdf")
		assertFile(t, want, string(blob))
		assert.Equal(t, "saved "+want+"\n", stdout(c))
	})

	t.Run("tool name", func(t *testing.T) {
		agents := srv.AddItem(fakedesklet.Item{
			Title: "AGENTS.md", Blob: blob,
			File: &fakedesklet.File{Size: int64(len(blob)), MIME: "text/markdown"},
		})
		dir := t.TempDir()
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Output: dir + "/", Args: GetArgs{Item: agents.ID}}))
		want := filepath.Join(dir, "_AGENTS.md")
		assertFile(t, want, string(blob))
		assert.NoFileExists(t, filepath.Join(dir, "AGENTS.md"))
		assert.Equal(t, "saved "+want+"\n", stdout(c))
	})

	t.Run("marks the saved file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "report.pdf")
		var marked []string
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		c.seams.markSaved = func(path string) error { marked = append(marked, path); return nil }
		require.NoError(t, runCmd(c, &GetCommand{Output: dest, Args: GetArgs{Item: file.ID}}))
		assert.Equal(t, []string{dest}, marked)
		want := stdout(c)

		c = loggedIn(t, srv, fakedesklet.ModeRead)
		c.seams.markSaved = func(string) error { return errors.New("no xattr") }
		require.NoError(t, runCmd(c, &GetCommand{Output: dest, Force: true, Args: GetArgs{Item: file.ID}}))
		assertFile(t, dest, string(blob))
		assert.Equal(t, want, stdout(c))
		assert.Equal(t, "warning: could not mark "+dest+" as downloaded: no xattr\n", stderr(c))
	})

	t.Run("to a file path", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "renamed.pdf")
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Output: dest, Args: GetArgs{Item: file.ID}}))
		assertFile(t, dest, string(blob))
		assert.Equal(t, "saved "+dest+"\n", stdout(c))
	})

	t.Run("to stdout, also in json mode", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = true
		require.NoError(t, runCmd(c, &GetCommand{Output: "-", Args: GetArgs{Item: file.ID}}))
		assert.Equal(t, string(blob), stdout(c))
		assert.Empty(t, stderr(c))
	})

	t.Run("meta", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Meta: true, Args: GetArgs{Item: file.ID}}))
		assert.Equal(t, "report.pdf\nfile, 15 bytes, application/pdf\n", stdout(c))

		c = loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = true
		require.NoError(t, runCmd(c, &GetCommand{Meta: true, Args: GetArgs{Item: file.ID}}))
		got := decodeGet(t, stdout(c))
		assert.Nil(t, got.SavedTo)
		require.NotNil(t, got.Item.File)
		assert.Equal(t, "application/pdf", got.Item.File.MIME)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("conflict", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "report.pdf")
		require.NoError(t, os.WriteFile(dest, []byte("mine"), 0o600))

		c := loggedIn(t, srv, fakedesklet.ModeRead)
		err := runCmd(c, &GetCommand{Output: dir, Args: GetArgs{Item: file.ID}})
		exists, ok := errors.AsType[*existsError](err)
		require.True(t, ok, "want existsError, got %v", err)
		assert.True(t, strings.HasSuffix(exists.Error(), "already exists"))
		assertFile(t, dest, "mine")
		assert.Empty(t, stdout(c))

		c = loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Output: dir, Force: true, Args: GetArgs{Item: file.ID}}))
		assertFile(t, dest, string(blob))
	})

	t.Run("unsafe title", func(t *testing.T) {
		dir := t.TempDir()
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &GetCommand{Output: dir, Args: GetArgs{Item: sneaky.ID}}))
		assertFile(t, filepath.Join(dir, "_.bashrc"), "png")
		_, err := os.Stat(filepath.Join(filepath.Dir(dir), ".bashrc"))
		assert.True(t, os.IsNotExist(err))
	})

	s3 := 0
	for _, r := range srv.Requests() {
		if r.S3 {
			s3++
			assert.False(t, r.Auth, "no bearer on the presigned GET")
		}
	}
	assert.Positive(t, s3)
}

func decodeGet(t *testing.T, s string) getView {
	t.Helper()
	var v getView
	require.NoError(t, json.Unmarshal([]byte(s), &v), s)
	return v
}

func gzipped(t *testing.T, s string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := zw.Write([]byte(s))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.String()
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestGetCommand_Execute_oversized(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	big := srv.AddItem(fakedesklet.Item{Title: "big.bin", Blob: make([]byte, 64<<10), File: &fakedesklet.File{Size: 10}})
	gz := gzipped(t, strings.Repeat("a", 64<<10))
	packed := srv.AddItem(fakedesklet.Item{Title: "packed.bin", Blob: []byte(gz), File: &fakedesklet.File{Size: int64(len(gz))}})

	dir := t.TempDir()
	c := loggedIn(t, srv, fakedesklet.ModeRead)
	err := runCmd(c, &GetCommand{Output: dir + "/", Args: GetArgs{Item: big.ID}})
	require.ErrorIs(t, err, agentapi.ErrTooLarge)
	renderError(c.printer(), err)
	assert.Empty(t, stdout(c))
	assertEmptyDir(t, dir)
	assert.Equal(t, "error: download: the file is larger than its declared size\n", stderr(c))

	srv.FailNext(http.MethodGet, "/bucket/blobs/"+packed.ID, http.StatusOK, gz, map[string]string{"Content-Encoding": "gzip"})
	c = loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &GetCommand{Output: dir + "/", Args: GetArgs{Item: packed.ID}}))
	assertFile(t, filepath.Join(dir, "packed.bin"), gz)
}
