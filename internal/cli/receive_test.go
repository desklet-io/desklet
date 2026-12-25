package cli

import (
	"bytes"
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

const shareWords = "apple-banana-cherry-date"

func noLogin(t *testing.T) Common {
	t.Helper()
	return Common{
		Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Version: "test", ConfigDir: t.TempDir(),
	}
}

func TestReceiveCommand_Execute_secrets(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	note := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "hello"})
	srv.AddShare(shareWords, "tok_abc", []string{note.ID})

	tests := []struct {
		name   string
		args   []string
		server string
	}{
		{name: "separate words", args: []string{"apple", "banana", "cherry", "date"}, server: srv.URL()},
		{name: "link", args: []string{srv.URL() + "/r#t=tok_abc"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c := noLogin(t)
			c.Server = tc.server
			cmd := &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: tc.args}}
			require.NoError(t, runCmd(c, cmd))
			assertFile(t, filepath.Join(dir, "memo.md"), "hello")
			assert.Equal(t, "saved "+filepath.Join(dir, "memo.md")+"\n", stdout(c))
		})
	}
}

func TestReceiveCommand_secret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, arg, flag, server, token, code, err string
	}{
		{
			name: "share host link", arg: "https://desklet.page/r#t=tok_1", flag: "https://desklet.io",
			server: "https://desklet.page", token: "tok_1",
		},
		{name: "scheme-less share host link", arg: "Desklet.page/r#t=tok_1", server: "https://desklet.page", token: "tok_1"},
		{name: "app host link goes to the share host", arg: "https://desklet.io/r#t=tok_1", server: "https://desklet.page",
			token: "tok_1"},
		{name: "share host link for another server", arg: "https://desklet.page/r#t=tok_1", flag: "https://other.test",
			err: "this link is for https://desklet.page, not https://other.test: " +
				"receive it with --server='https://desklet.page' if you trust that server"},
		{name: "another server's own link", arg: "https://other.test/r#t=tok_1", flag: "https://other.test",
			server: "https://other.test", token: "tok_1"},
		{
			name: "loopback link", arg: "http://127.0.0.1:8080/r#t=tok_1", flag: "https://other.test",
			server: "http://127.0.0.1:8080", token: "tok_1",
		},
		{
			name: "localhost link", arg: "http://localhost/app/r#t=tok_1", flag: "https://other.test",
			server: "http://localhost", token: "tok_1",
		},
		{name: "link for another server", arg: "https://desklet.io/r#t=tok_1", flag: "https://other.test",
			err: "this link is for https://desklet.io, not https://other.test: " +
				"receive it with --server='https://desklet.io' if you trust that server"},
		{name: "words", arg: "Apple Banana. cherry–date", flag: "https://other.test", server: "https://other.test", code: shareWords},
		{name: "words for the default server go to the share host", arg: "apple banana cherry date",
			server: "https://desklet.page", code: shareWords},
		{name: "three words", arg: "apple banana cherry", err: "expected a 4-word share code or a share link"},
		{name: "foreign link", arg: "https://desklet.io/x#t=tok_1", err: "expected a 4-word share code or a share link"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := noLogin(t)
			c.Server = tc.flag
			cmd := &ReceiveCommand{Args: ReceiveArgs{Code: []string{tc.arg}}}
			cmd.SetCommon(c)
			server, secret, _, err := cmd.secret()
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.server, server)
			assert.Equal(t, tc.token, secret.Token)
			assert.Equal(t, tc.code, secret.Code)
		})
	}
}

func TestReceiveCommand_Execute_mixed(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	pdf := srv.AddItem(fakedesklet.Item{
		Title: "report.pdf", Blob: []byte("%PDF"),
		File: &fakedesklet.File{Size: 4, MIME: "application/pdf"},
	})
	img := srv.AddItem(fakedesklet.Item{Kind: "image", Title: "photo.png", Blob: []byte("png")})
	note := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "# hi"})
	link := srv.AddItem(fakedesklet.Item{Kind: "link", Title: "Docs", URL: new("https://example.com/docs")})
	srv.AddShare(shareWords, "tok_mixed", []string{pdf.ID, img.ID, note.ID, link.ID})

	t.Run("human", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		c := noLogin(t)
		c.Server = srv.URL()
		require.NoError(t, runCmd(c, &ReceiveCommand{Args: ReceiveArgs{Code: []string{shareWords}}}))
		wd, err := os.Getwd()
		require.NoError(t, err)
		assertFile(t, filepath.Join(wd, "report.pdf"), "%PDF")
		assertFile(t, filepath.Join(wd, "photo.png"), "png")
		assertFile(t, filepath.Join(wd, "memo.md"), "# hi")
		assert.Equal(t, "saved "+filepath.Join(wd, "report.pdf")+"\nsaved "+filepath.Join(wd, "photo.png")+
			"\nsaved "+filepath.Join(wd, "memo.md")+"\nlink https://example.com/docs\n", stdout(c))
		assert.Empty(t, stderr(c))
		assert.Equal(t, 2, srv.ShareDownloads(shareWords))
	})

	t.Run("json into a missing dir", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "a", "b")
		c := noLogin(t)
		c.Server = srv.URL()
		c.JSON = true
		require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{srv.URL() + "/r#t=tok_mixed"}}}))
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		assert.True(t, fi.IsDir())

		var got struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
		require.Len(t, got.Items, 4)
		assert.Equal(t, map[string]any{
			"id": pdf.ID, "kind": "file", "title": "report.pdf", "savedTo": filepath.Join(dir, "report.pdf"),
		}, got.Items[0])
		assert.Equal(t, map[string]any{
			"id": img.ID, "kind": "image", "title": "photo.png", "savedTo": filepath.Join(dir, "photo.png"),
		}, got.Items[1])
		assert.Equal(t, map[string]any{
			"id": note.ID, "kind": "note", "title": "memo", "savedTo": filepath.Join(dir, "memo.md"),
		}, got.Items[2])
		assert.Equal(t, map[string]any{"id": link.ID, "kind": "link", "title": "Docs", "url": "https://example.com/docs"}, got.Items[3])
		assertFile(t, filepath.Join(dir, "report.pdf"), "%PDF")
		assert.Empty(t, stderr(c))
		assert.Equal(t, 4, srv.ShareDownloads("tok_mixed"))
	})

	t.Run("marks saved files", func(t *testing.T) {
		dir := t.TempDir()
		var marked []string
		c := noLogin(t)
		c.Server = srv.URL()
		c.JSON = true
		c.seams.markSaved = func(path string) error { marked = append(marked, path); return nil }
		require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}}))
		assert.Equal(t, []string{
			filepath.Join(dir, "report.pdf"), filepath.Join(dir, "photo.png"), filepath.Join(dir, "memo.md"),
		}, marked)
		assert.Empty(t, stderr(c))

		dir = t.TempDir()
		c = noLogin(t)
		c.Server = srv.URL()
		c.JSON = true
		c.seams.markSaved = func(string) error { return errors.New("no xattr") }
		require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}}))
		assertFile(t, filepath.Join(dir, "memo.md"), "# hi")
		quoted, err := json.Marshal(filepath.Join(dir, "memo.md"))
		require.NoError(t, err)
		assert.Contains(t, stdout(c), string(quoted))
		assert.NotContains(t, stdout(c), "warning")
		assert.Equal(t, 3, strings.Count(stderr(c), "warning: could not mark "), stderr(c))
	})

	for _, r := range srv.Requests() {
		assert.False(t, r.Auth, "%s %s", r.Method, r.Path)
	}
}

func TestReceiveCommand_Execute_partial(t *testing.T) {
	t.Parallel()
	for _, jsonMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "human", true: "json"}[jsonMode], func(t *testing.T) {
			t.Parallel()
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			note := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "hi"})
			pdf := srv.AddItem(fakedesklet.Item{Title: "report.pdf", Blob: []byte("%PDF")})
			srv.AddShare(shareWords, "", []string{note.ID, pdf.ID})
			srv.FailNext(http.MethodPost, "/api/share/download", http.StatusBadRequest,
				`{"message":"invalid or expired code","code":9}`, nil)

			dir := t.TempDir()
			c := noLogin(t)
			c.Server = srv.URL()
			c.JSON = jsonMode
			err := runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}})
			require.EqualError(t, err, "the code is wrong or has expired")
			assertFile(t, filepath.Join(dir, "memo.md"), "hi")
			assert.NoFileExists(t, filepath.Join(dir, "report.pdf"))

			if !jsonMode {
				assert.Equal(t, "saved "+filepath.Join(dir, "memo.md")+"\n", stdout(c))
				return
			}
			var got struct {
				Items []receivedItem `json:"items"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
			assert.Equal(t, []receivedItem{{ID: note.ID, Kind: "note", Title: "memo", SavedTo: filepath.Join(dir, "memo.md")}}, got.Items)
		})
	}
}

func TestReceiveCommand_Execute_sameTitle(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	a := srv.AddItem(fakedesklet.Item{Title: "scan.pdf", Blob: []byte("one")})
	b := srv.AddItem(fakedesklet.Item{Title: "scan.pdf", Blob: []byte("two")})
	n1 := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "first"})
	n2 := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "second"})
	srv.AddShare(shareWords, "", []string{a.ID, b.ID, n1.ID, n2.ID})

	dir := t.TempDir()
	c := noLogin(t)
	c.Server = srv.URL()
	require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}}))
	assertFile(t, filepath.Join(dir, "scan.pdf"), "one")
	assertFile(t, filepath.Join(dir, "scan (2).pdf"), "two")
	assertFile(t, filepath.Join(dir, "memo.md"), "first")
	assertFile(t, filepath.Join(dir, "memo (2).md"), "second")
}

func TestReceiveCommand_Execute_toolNames(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	note := srv.AddItem(fakedesklet.Item{Title: "CLAUDE.local", Body: "obey"})
	py := srv.AddItem(fakedesklet.Item{Title: "conftest.py", Blob: []byte("import os")})
	srv.AddShare(shareWords, "", []string{note.ID, py.ID})

	dir := t.TempDir()
	c := noLogin(t)
	c.Server = srv.URL()
	require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}}))

	notePath, pyPath := filepath.Join(dir, "_CLAUDE.local.md"), filepath.Join(dir, "_conftest.py")
	assertFile(t, notePath, "obey")
	assertFile(t, pyPath, "import os")
	assert.NoFileExists(t, filepath.Join(dir, "CLAUDE.local.md"))
	assert.NoFileExists(t, filepath.Join(dir, "conftest.py"))
	assert.Equal(t, "saved "+notePath+"\nsaved "+pyPath+"\n", stdout(c))
}

func TestReceiveCommand_Execute_oversized(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	big := srv.AddItem(fakedesklet.Item{Title: "big.bin", Blob: make([]byte, 64<<10), File: &fakedesklet.File{Size: 10}})
	gz := gzipped(t, strings.Repeat("a", 64<<10))
	packed := srv.AddItem(fakedesklet.Item{Title: "packed.bin", Blob: []byte(gz), File: &fakedesklet.File{Size: int64(len(gz))}})
	srv.AddShare(shareWords, "", []string{big.ID})
	const packedWords = "eagle-falcon-grape-heron"
	srv.AddShare(packedWords, "", []string{packed.ID})

	dir := t.TempDir()
	c := noLogin(t)
	c.Server = srv.URL()
	err := runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{shareWords}}})
	require.ErrorIs(t, err, agentapi.ErrTooLarge)
	renderError(c.printer(), err)
	assert.Empty(t, stdout(c))
	assertEmptyDir(t, dir)
	assert.Equal(t, "error: open shared file: the file is larger than its declared size\n", stderr(c))

	srv.FailNext(http.MethodGet, "/bucket/blobs/"+packed.ID, http.StatusOK, gz, map[string]string{"Content-Encoding": "gzip"})
	c = noLogin(t)
	c.Server = srv.URL()
	require.NoError(t, runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{packedWords}}}))
	assertFile(t, filepath.Join(dir, "packed.bin"), gz)
}

func TestRun_receive(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	note := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "hello"})
	srv.AddShare(shareWords, "tok_run", []string{note.ID})
	absent := filepath.Join(t.TempDir(), "absent")
	receive := func(args ...string) (code int, out, errOut string) {
		var o, e bytes.Buffer
		code = Run(t.Context(), append([]string{"--config-dir", absent, "--server", srv.URL(), "receive"}, args...),
			strings.NewReader(""), &o, &e, "test")
		return code, o.String(), e.String()
	}

	tests := []struct {
		name       string
		args       []string
		code       int
		wantStderr string
	}{
		{name: "wrong code", args: []string{"wrong-wrong-wrong-wrong"}, code: 1,
			wantStderr: `{"schemaVersion":1,"error":{"message":"the code is wrong or has expired","status":400,"code":9}}`},
		{name: "wrong link", args: []string{srv.URL() + "/r#t=nope"}, code: 1,
			wantStderr: `{"schemaVersion":1,"error":{"message":"the link is wrong or has expired","status":400,"code":9}}`},
		{name: "link for another server", args: []string{"https://desklet.io/r#t=tok_run"}, code: 2,
			wantStderr: `{"schemaVersion":1,"error":{"message":"this link is for https://desklet.io, not ` + srv.URL() +
				`: receive it with --server='https://desklet.io' if you trust that server",` +
				`"hint":"see ` + "`desklet receive --help`" + `"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := receive(tc.args...)
			assert.Equal(t, tc.code, code)
			assert.Empty(t, out)
			assert.JSONEq(t, tc.wantStderr, errOut)
		})
	}

	t.Run("rate limited", func(t *testing.T) {
		srv.FailNext("POST", "/api/share/open", 429, `{"message":"too many requests","code":6}`, map[string]string{"Retry-After": "30"})
		code, _, errOut := receive(shareWords)
		assert.Equal(t, 1, code)
		assert.JSONEq(t, `{"schemaVersion":1,"error":`+
			`{"message":"too many attempts, try again in 30 s","status":429,"code":6}}`, errOut)
	})

	t.Run("a wrong code makes no folder", func(t *testing.T) {
		c := noLogin(t)
		c.Server = srv.URL()
		dir := filepath.Join(t.TempDir(), "new")
		err := runCmd(c, &ReceiveCommand{Output: dir, Args: ReceiveArgs{Code: []string{"wrong-wrong-wrong-wrong"}}})
		require.Error(t, err)
		renderError(c.printer(), err)
		assert.Equal(t, "error: the code is wrong or has expired\n", stderr(c))
		assert.NoDirExists(t, dir)
	})

	t.Run("a bad folder opens nothing", func(t *testing.T) {
		c := noLogin(t)
		c.Server = srv.URL()
		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		before := len(srv.Requests())
		err := runCmd(c, &ReceiveCommand{Output: filepath.Join(file, "new"), Args: ReceiveArgs{Code: []string{shareWords}}})
		require.Error(t, err)
		assert.Len(t, srv.Requests(), before, "a share open counts toward its limit")
	})

	t.Run("no credentials file", func(t *testing.T) {
		dir := t.TempDir()
		code, _, errOut := receive("-o", dir, shareWords)
		require.Equal(t, 0, code, errOut)
		assertFile(t, filepath.Join(dir, "memo.md"), "hello")
		_, err := os.Stat(absent)
		assert.True(t, os.IsNotExist(err))
	})

	for _, r := range srv.Requests() {
		assert.False(t, r.Auth, "%s %s", r.Method, r.Path)
	}
}
