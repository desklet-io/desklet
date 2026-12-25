package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestRun_exitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		args       []string
		code       int
		wantStdout string
		wantStderr string
	}{
		{name: "help lists commands", args: []string{"--help"}, code: 0, wantStdout: "logout"},
		{name: "unknown flag", args: []string{"--bogus"}, code: 2, wantStderr: `unknown flag \"bogus\"`},
		{name: "version", args: []string{"--version"}, code: 0, wantStdout: "desklet v9.9.9\n"},
		{name: "version with extra word", args: []string{"-V", "foo"}, code: 2, wantStderr: `unknown command \"foo\"`},
		{name: "logout extra argument", args: []string{"logout", "typo"}, code: 2, wantStderr: `unexpected argument \"typo\"`},
		{name: "slash text is an argument", args: []string{"tasks", "post", "tsk_1", "/done"}, code: 2,
			wantStderr: `missing --kind`},
		{name: "sandbox-init takes its own arguments", args: []string{"host", "sandbox-init", "--bogus"}, code: 2,
			wantStderr: `sandbox-init: unexpected argument "--bogus"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run(t.Context(), tc.args, strings.NewReader(""), &stdout, &stderr, "v9.9.9")
			assert.Equal(t, tc.code, code)
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			} else {
				assert.Empty(t, stdout.String())
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			} else {
				assert.Empty(t, stderr.String())
			}
		})
	}
}

func TestRun_versionWins(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	tests := []struct {
		name string
		args []string
	}{
		{name: "a command that changes state", args: []string{"logout", "-V"}},
		{name: "a command without its argument", args: []string{"get", "-V"}},
		{name: "a group without its command", args: []string{"host", "--version"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeAppend)
			dir := c.ConfigDir
			t.Setenv("DESKLET_CONFIG_DIR", dir)
			assert.Equal(t, 0, run(&c, tc.args), stderr(c))
			assert.Equal(t, "desklet test\n", stdout(c))
			assert.Empty(t, stderr(c))

			_, err := credentials.NewStore(dir).Load()
			require.NoError(t, err, "the command did not run")
		})
	}
	assert.Empty(t, srv.Requests(), "no command reached the server")
}

func TestRun_usageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, msg, hint string
		args            []string
	}{
		{name: "unknown command", args: []string{"lss"},
			msg: `unknown command "lss", did you mean "ls"?`, hint: "see `desklet --help`"},
		{name: "unknown subcommand of an optional group", args: []string{"tasks", "tak"},
			msg: "unknown command \"tak\" for `desklet tasks`, did you mean \"take\"?", hint: "see `desklet tasks --help`"},
		{name: "unknown subcommand of a required group", args: []string{"host", "foldr"},
			msg: "unknown command \"foldr\" for `desklet host`, did you mean \"folder\"?", hint: "see `desklet host --help`"},
		{name: "delete is refused", args: []string{"rm", "itm_1"},
			msg: `unknown command "rm", desklet never deletes: delete items in the Desklet app`, hint: "see `desklet --help`"},
		{name: "no parser internals", args: []string{"ls", "--limit=abc"},
			msg: `invalid --limit "abc": use a whole number`, hint: "see `desklet ls --help`"},
		{name: "a bad value of a flag with a short name", args: []string{"host", "logs", "-n", "x"},
			msg: `invalid --lines "x": use a whole number`, hint: "see `desklet host logs --help`"},
		{name: "bad choice", args: []string{"ls", "--kind=movie"},
			msg:  `invalid --kind "movie": use note, link, image or file`,
			hint: "see `desklet ls --help`"},
		{name: "no value", args: []string{"search", "x", "--desk"},
			msg: "--desk needs a value", hint: "see `desklet search --help`"},
		{name: "missing argument", args: []string{"get"},
			msg: "missing item", hint: "see `desklet get --help`"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := &Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr, Version: "v9.9.9"}
			assert.Equal(t, 2, run(c, tc.args))
			assert.Empty(t, stdout.String())
			assert.Equal(t, "error: "+tc.msg+"\nhint: "+tc.hint+"\n", stderr.String())
		})
	}

	t.Run("json", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		c := &Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr, Version: "v9.9.9"}
		assert.Equal(t, 2, run(c, []string{"--json", "ls", "--kind=movie"}))
		assert.Empty(t, stdout.String())

		var got struct {
			Error errorView `json:"error"`
		}
		require.NoError(t, json.Unmarshal(stderr.Bytes(), &got))
		assert.Equal(t, errorView{Message: `invalid --kind "movie": use note, link, image or file`,
			Hint: "see `desklet ls --help`"}, got.Error)
	})
}

func TestSuggest(t *testing.T) {
	t.Parallel()
	root := []string{"login", "logout", "desks", "ls", "get", "put", "note", "search", "tasks", "status", "host"}
	tests := []struct {
		name    string
		choices []string
		want    string
	}{
		{name: "lss", choices: root, want: "ls"},
		{name: "prot", choices: []string{"folder", "protection", "status"}, want: "protection"},
		{name: "xyz", choices: root, want: ""},
		{name: "ab", choices: root, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, suggest(tc.name, tc.choices))
		})
	}
}

func loggedIn(t *testing.T, srv *fakedesklet.Server, mode string) Common {
	t.Helper()
	dir := t.TempDir()
	access, refresh := srv.IssueTokens(mode)
	require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{
		Server: srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))
	return Common{
		Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Version: "test", ConfigDir: dir,
	}
}

func stdout(c Common) string { return c.Stdout.(*bytes.Buffer).String() }
func stderr(c Common) string { return c.Stderr.(*bytes.Buffer).String() }

func TestNormalizeServer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want, err string
	}{
		{in: "https://desklet.io/", want: "https://desklet.io"},
		{in: "HTTP://LocalHost:8080", want: "http://localhost:8080"},
		{in: " http://localhost ", want: "http://localhost"},
		{in: "http://desklet.io", err: "use https"},
		{in: "desklet.io", err: "scheme"},
		{in: "https://", err: "host"},
		{in: "https://u:p@desklet.io", err: "host"},
		{in: "https://desklet.io/api", err: "no path"},
		{in: "https://desklet.io?x=1", err: "no path"},
		{in: "https://desklet.io?", err: "no path"},
		{in: "https://desklet.io#top", err: "no path"},
		{in: "http://%zz", err: "invalid server"},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			got, err := normalizeServer(tc.in)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				_, ok := errors.AsType[*flags.Error](err)
				assert.True(t, ok, "a usage error")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCommon_server(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{Server: "http://localhost", AccessToken: "a"}))
	empty := t.TempDir()

	tests := []struct {
		name      string
		dir       string
		env       string
		needLogin bool
		want      string
		err       string
	}{
		{name: "default", dir: empty, want: DefaultServer},
		{name: "stored", dir: dir, want: "http://localhost"},
		{name: "env wins without login", dir: dir, env: "https://desklet.io/", want: "https://desklet.io"},
		{name: "env equal to stored", dir: dir, env: "http://LOCALHOST/", needLogin: true, want: "http://localhost"},
		{
			name: "env mismatch", dir: dir, env: "https://desklet.io", needLogin: true,
			err: "logged in to http://localhost, not https://desklet.io",
		},
		{name: "not logged in", dir: empty, needLogin: true, err: "not logged in"},
		{name: "bad env", dir: empty, env: "desklet.io", err: "scheme"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DESKLET_SERVER", tc.env)
			t.Setenv("DESKLET_CONFIG_DIR", tc.dir)
			var opts Options
			c := &Common{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
			parser := flags.NewParser(&opts, flags.None)
			parser.SubcommandsOptional = true
			_, err := parser.ParseArgs(nil)
			require.NoError(t, err)
			c.apply(&opts)

			got, err := c.server(tc.needLogin)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestResolveDesk(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	api, err := c.api()
	require.NoError(t, err)

	tests := []struct {
		ref, want, err string
	}{
		{ref: "dsk_99", want: "dsk_99"},
		{ref: "wORK", want: fakedesklet.WorkDeskID},
		{ref: "Wor", err: `no desk named "Wor", the desks are "Inbox", "Work"`},
	}
	for _, tc := range tests {
		t.Run(tc.ref, func(t *testing.T) {
			got, err := resolveDesk(t.Context(), api, tc.ref)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestInboxDesk(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeRead)
	api, err := c.api()
	require.NoError(t, err)

	d, err := inboxDesk(t.Context(), api)
	require.NoError(t, err)
	assert.Equal(t, fakedesklet.InboxID, d.ID)

	srv.FailNext(http.MethodGet, fakedesklet.APIPrefix+"/desks", http.StatusOK,
		`{"mode":"read","desks":[{"id":"dsk_2","name":"Work","position":1,"inbox":false,"openCount":null}]}`, nil)
	_, err = inboxDesk(t.Context(), api)
	require.EqualError(t, err, "this connection has no inbox: name a desk")
}

func TestCommon_HTTPClient(t *testing.T) {
	t.Parallel()
	var gotUA string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		http.Redirect(w, r, "/elsewhere?X-Amz-Signature=secret", http.StatusFound)
	}))
	t.Cleanup(ts.Close)

	var logs bytes.Buffer
	c := Common{Version: "v1.2.3", Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/items/1?token=secret", http.NoBody)
	require.NoError(t, err)
	resp, err := c.HTTPClient().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, "desklet-cli/v1.2.3 ("+runtime.GOOS+"; "+runtime.GOARCH+")", gotUA)
	assert.Equal(t, http.StatusFound, resp.StatusCode)
	assert.Contains(t, logs.String(), "method=GET")
	assert.Contains(t, logs.String(), "path=/items/1")
	assert.Contains(t, logs.String(), "status=302")
	assert.Contains(t, logs.String(), "duration=")
	assert.NotContains(t, logs.String(), "secret")
	assert.NotContains(t, logs.String(), "elsewhere")
}

func TestRun_debugLog(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	tests := []struct {
		name string
		args []string
	}{
		{name: "debug flag", args: []string{"--debug", "desks"}},
		{name: "hidden dbg alias", args: []string{"--dbg", "desks"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			t.Setenv("DESKLET_CONFIG_DIR", c.ConfigDir)
			creds, err := credentials.NewStore(c.ConfigDir).Load()
			require.NoError(t, err)

			var out, errOut bytes.Buffer
			code := Run(t.Context(), tc.args, strings.NewReader(""), &out, &errOut, "test")
			require.Equal(t, 0, code, errOut.String())
			assert.NotEmpty(t, out.String())
			assert.Contains(t, errOut.String(), "level=DEBUG msg=request method=GET")
			assert.Contains(t, errOut.String(), "path=/api/agent/v1/desks status=200")
			assert.NotContains(t, errOut.String(), creds.AccessToken)
		})
	}

	var help, errOut bytes.Buffer
	require.Equal(t, 0, Run(t.Context(), []string{"--help"}, strings.NewReader(""), &help, &errOut, "test"))
	assert.Contains(t, help.String(), "--debug")
	assert.NotContains(t, help.String(), "--dbg")
}

func TestRun_interrupted(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	tests := []struct {
		name   string
		signal os.Signal
		json   bool
		code   int
		stderr string
	}{
		{name: "ctrl-c human", signal: os.Interrupt, code: 130, stderr: "error: interrupted\n"},
		{name: "terminated json", signal: syscall.SIGTERM, json: true, code: 143,
			stderr: `{"schemaVersion":1,"error":{"message":"interrupted"}}` + "\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(InterruptedError{Signal: tc.signal})

			c := loggedIn(t, srv, fakedesklet.ModeRead)
			t.Setenv("DESKLET_CONFIG_DIR", c.ConfigDir)
			c.Ctx, c.JSON = ctx, tc.json
			assert.Equal(t, tc.code, run(&c, []string{"desks"}))
			assert.Empty(t, stdout(c))
			assert.Equal(t, tc.stderr, stderr(c))

			ok := Common{Ctx: ctx, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Version: "v9.9.9", JSON: tc.json}
			assert.Equal(t, 0, run(&ok, []string{"-V"}), stderr(ok))
			assert.Equal(t, "desklet v9.9.9\n", stdout(ok))
		})
	}
}

func TestCommon_api(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	var waited []time.Duration
	c.seams.pollWait = func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		return nil
	}
	api, err := c.api()
	require.NoError(t, err)

	srv.FailNext(http.MethodGet, fakedesklet.APIPrefix+"/desks", http.StatusTooManyRequests,
		`{"message":"slow down","code":6}`, map[string]string{"Retry-After": "1"})
	list, err := api.Desks(t.Context())
	require.NoError(t, err)
	assert.Len(t, list.Desks, 2)
	assert.Equal(t, "rate limited, retrying in 1s\n", stderr(c))
	assert.Equal(t, []time.Duration{time.Second}, waited, "the retry waits as long as Retry-After says")
	assert.Empty(t, stdout(c))
}

func TestRun_readOnlyConfig(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix permissions enforced")
	}
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeRead)
	st := credentials.NewStore(c.ConfigDir)
	saved, err := st.Load()
	require.NoError(t, err)
	saved.ExpiresAt = time.Now().Add(-time.Minute)
	require.NoError(t, st.Save(saved))
	unlock, err := st.Lock(t.Context())
	require.NoError(t, err)
	unlock()
	require.NoError(t, os.Chmod(c.ConfigDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(c.ConfigDir, 0o700) })
	t.Setenv("DESKLET_CONFIG_DIR", c.ConfigDir)
	t.Setenv("DESKLET_SERVER", srv.URL())

	t.Run("json", func(t *testing.T) {
		var out, errOut bytes.Buffer
		assert.Equal(t, 1, Run(t.Context(), []string{"desks"}, strings.NewReader(""), &out, &errOut, "test"))
		assert.Empty(t, out.String())
		var got struct {
			Error map[string]any `json:"error"`
		}
		require.NoError(t, json.Unmarshal(errOut.Bytes(), &got), errOut.String())
		assert.Contains(t, got.Error["message"], "not writable")
		assert.Contains(t, got.Error["hint"], "do not log in again")
	})

	t.Run("human", func(t *testing.T) {
		err := runCmd(c, &DesksCommand{})
		require.ErrorIs(t, err, credentials.ErrNotWritable)
		var out bytes.Buffer
		renderError(printer{out: &out, err: &out}, err)
		assert.Contains(t, out.String(), "error: list desks: the credentials folder is not writable")
		assert.Contains(t, out.String(), "hint: allow writes to that folder")
	})

	assert.Zero(t, srv.RefreshGrants())

	require.NoError(t, os.Chmod(c.ConfigDir, 0o700))
	c.Stdout, c.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
	require.NoError(t, runCmd(c, &DesksCommand{}))
	assert.Equal(t, 1, srv.RefreshGrants())
}
