package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestPutCommand_Execute(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{MultipartThreshold: 64, PartSize: 32})
	dir := t.TempDir()
	png := writeFile(t, dir, "cat.png", "\x89PNG\r\n\x1a\nfake image")
	txt := writeFile(t, dir, "notes.txt", "plain text")
	big := writeFile(t, dir, "big.bin", strings.Repeat("0123456789", 10))
	orig := srv.AddItem(fakedesklet.Item{Title: "v1", DeskID: fakedesklet.WorkDeskID})

	t.Run("two files", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		require.NoError(t, runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{png, txt}}}))
		items := decodeItems(t, stdout(c))
		require.Len(t, items, 2)
		assert.Equal(t, "image", items[0].Kind)
		assert.Equal(t, "cat.png", items[0].Title)
		assert.Equal(t, "image/png", items[0].File.MIME)
		assert.Equal(t, "file", items[1].Kind)
		assert.Equal(t, "text/plain", items[1].File.MIME)
		for _, it := range items {
			assert.Equal(t, "ready", it.UploadStatus)
			assert.Equal(t, fakedesklet.InboxID, it.DeskID)
			assert.Equal(t, "Desklet CLI", it.Author.Name)
		}
		assert.Empty(t, stderr(c))
	})

	t.Run("human", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		require.NoError(t, runCmd(c, &PutCommand{Desk: "work", Args: PutArgs{Sources: []string{txt}}}))
		assert.Regexp(t, `^ID\s+KIND\s+TITLE\s+DESK\nitm_\d+\s+file\s+notes\.txt\s+dsk_2\n$`, stdout(c))
	})

	t.Run("multipart", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		require.NoError(t, runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{big}}}))
		items := decodeItems(t, stdout(c))
		require.Len(t, items, 1)
		assert.Equal(t, "ready", items[0].UploadStatus)
		assert.EqualValues(t, 100, items[0].File.Size)

		c = loggedIn(t, srv, fakedesklet.ModeAppend)
		require.NoError(t, runCmd(c, &GetCommand{Output: "-", Args: GetArgs{Item: items[0].ID}}))
		assert.Equal(t, strings.Repeat("0123456789", 10), stdout(c))
	})

	t.Run("link with title", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		require.NoError(t, runCmd(c, &PutCommand{Title: "Docs", Args: PutArgs{Sources: []string{"https://example.com/docs"}}}))
		items := decodeItems(t, stdout(c))
		require.Len(t, items, 1)
		assert.Equal(t, "link", items[0].Kind)
		assert.Equal(t, "Docs", items[0].Title)
		require.NotNil(t, items[0].URL)
		assert.Equal(t, "https://example.com/docs", *items[0].URL)
	})

	t.Run("version of", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		require.NoError(t, runCmd(c, &PutCommand{VersionOf: orig.ID, ReplyTo: orig.ID, Args: PutArgs{Sources: []string{txt}}}))
		items := decodeItems(t, stdout(c))
		require.Len(t, items, 1)
		require.NotNil(t, items[0].VersionOf)
		assert.Equal(t, orig.ID, *items[0].VersionOf)
		assert.Equal(t, 2, items[0].Version)
		assert.Equal(t, fakedesklet.WorkDeskID, items[0].DeskID)
		require.NotNil(t, items[0].InReplyTo)
		assert.Equal(t, orig.ID, *items[0].InReplyTo)
	})

	t.Run("version summary", func(t *testing.T) {
		for _, src := range []string{txt, "https://example.com/v2"} {
			c := loggedIn(t, srv, fakedesklet.ModeAppend)
			c.JSON = true
			cmd := &PutCommand{VersionOf: orig.ID, Summary: "fixed the totals", Args: PutArgs{Sources: []string{src}}}
			require.NoError(t, runCmd(c, cmd))
			items := decodeItems(t, stdout(c))
			require.Len(t, items, 1)
			it, ok := srv.Item(items[0].ID)
			require.True(t, ok)
			assert.Equal(t, "fixed the totals", it.Summary, src)
		}
	})

	t.Run("symlink inside the folder", func(t *testing.T) {
		wd := t.TempDir()
		writeFile(t, wd, "real.txt", "linked text")
		if err := os.Symlink("real.txt", filepath.Join(wd, "alias.txt")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Chdir(wd)

		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		require.NoError(t, runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{"alias.txt"}}}))
		assert.Contains(t, stdout(c), "alias.txt")
	})

	s3 := 0
	for _, r := range srv.Requests() {
		if r.S3 {
			s3++
			assert.False(t, r.Auth, "no bearer on a presigned PUT")
		}
	}
	assert.Positive(t, s3)
}

func TestPutCommand_Execute_badSources(t *testing.T) {
	dir := t.TempDir()
	empty := writeFile(t, dir, "empty.txt", "")
	outside := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(outside, "ssh"), 0o700))
	secret := writeFile(t, filepath.Join(outside, "ssh"), "id_rsa", "private key")
	writeFile(t, outside, "token", "secret token")
	wd := t.TempDir()
	linkErr := errors.Join(
		os.Symlink(secret, filepath.Join(wd, "screenshot.png")),
		os.Symlink(filepath.Dir(secret), filepath.Join(wd, "keys")),
	)
	t.Chdir(wd)

	tests := []struct {
		name, arg, want string
		link            bool
		usage           bool
	}{
		{name: "empty file", arg: empty, want: "the file is empty"},
		{name: "directory", arg: dir, want: "put " + dir + ": a folder; put uploads files", usage: true},
		{name: "missing", arg: filepath.Join(dir, "nope"), want: "put " + filepath.Join(dir, "nope") + ": no such file",
			usage: true},
		{
			name: "symlink outside", arg: "screenshot.png", link: true,
			want: "put screenshot.png: a symlink to a file outside the current folder",
		},
		{
			name: "linked folder outside", arg: filepath.Join("keys", "id_rsa"), link: true,
			want: "a symlink to a file outside the current folder",
		},
		{
			name: "up from a linked folder", arg: strings.Join([]string{"keys", "..", "token"}, string(filepath.Separator)), link: true,
			want: "a symlink to a file outside the current folder",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.link && linkErr != nil {
				t.Skipf("symlinks unavailable: %v", linkErr)
			}

			srv := fakedesklet.New(t, fakedesklet.Opts{})
			c := loggedIn(t, srv, fakedesklet.ModeAppend)
			err := runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{"https://example.com", tc.arg}}})
			require.ErrorContains(t, err, tc.want)
			_, usage := errors.AsType[*flags.Error](err)
			assert.Equal(t, tc.usage, usage, "a bad argument exits 2")
			assert.Empty(t, stdout(c))
			assert.Empty(t, srv.Requests(), "no request before the sources are checked")
		})
	}
}

func TestRun_put(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small := writeFile(t, dir, "small.txt", "tiny")
	large := writeFile(t, dir, "large.txt", strings.Repeat("x", 20))

	run := func(t *testing.T, srv *fakedesklet.Server, args ...string) (code int, out, errOut string) {
		t.Helper()
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		var o, e bytes.Buffer
		code = Run(t.Context(), append([]string{"--config-dir", c.ConfigDir}, args...), strings.NewReader(""), &o, &e, "test")
		return code, o.String(), e.String()
	}

	t.Run("usage errors", func(t *testing.T) {
		srv := fakedesklet.New(t, fakedesklet.Opts{})
		tests := []struct {
			name string
			args []string
			want string
		}{
			{name: "title with a file", args: []string{"put", "--title=x", small}, want: "--title only goes with a single link"},
			{
				name: "version-of with two", args: []string{"put", "--version-of=itm_1", small, small},
				want: "--version-of takes a single path or url",
			},
			{
				name: "summary without version-of", args: []string{"put", "--summary=why", small},
				want: "--summary only goes with --version-of",
			},
			{name: "summary too long", args: []string{"put", "--version-of=itm_1", "--summary=" + strings.Repeat("é", 201), small},
				want: "--summary is longer than 200 characters"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				code, out, errOut := run(t, srv, tc.args...)
				assert.Equal(t, 2, code)
				assert.Empty(t, out)
				assert.Contains(t, errOut, tc.want)
			})
		}
		assert.Empty(t, srv.Requests())
	})

	t.Run("second file fails", func(t *testing.T) {
		srv := fakedesklet.New(t, fakedesklet.Opts{MaxFileSize: 10})
		code, out, errOut := run(t, srv, "put", small, large, small)
		assert.Equal(t, 1, code)
		items := decodeItems(t, out)
		require.Len(t, items, 1)
		assert.Equal(t, "small.txt", items[0].Title)
		assert.JSONEq(t, `{"schemaVersion":1,"error":`+
			`{"message":"the file is too large (file_size limit: 10)","status":403,"code":11}}`, errOut)
	})

	t.Run("second file fails human", func(t *testing.T) {
		srv := fakedesklet.New(t, fakedesklet.Opts{MaxFileSize: 10})
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		err := runCmd(c, &PutCommand{Args: PutArgs{Sources: []string{small, large}}})
		require.ErrorContains(t, err, "put "+large)
		assert.Regexp(t, `^ID\s+KIND\s+TITLE\s+DESK\nitm_\d+\s+file\s+small\.txt\s+dsk_1\n$`, stdout(c))
	})
}

func TestDetectMIME(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tests := []struct {
		name, content, want string
	}{
		{name: "a.JPG", want: "image/jpeg"},
		{name: "a.html", want: "text/html"},
		{name: "README", content: "just some text", want: "text/plain"},
		{name: "blob", content: "%PDF-1.7", want: "application/pdf"},
		{name: "raw", content: "\x00\x01\x02", want: "application/octet-stream"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			content := tc.content
			if content == "" {
				content = "x"
			}
			got, err := detectMIME(writeFile(t, dir, tc.name, content))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func decodeItems(t *testing.T, s string) []agentapi.Item {
	t.Helper()
	var v itemsView
	require.NoError(t, json.Unmarshal([]byte(s), &v), s)
	return v.Items
}
