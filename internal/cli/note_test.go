package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestNoteCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	orig := srv.AddItem(fakedesklet.Item{Title: "question"})

	tests := []struct {
		name       string
		cmd        NoteCommand
		stdin      string
		terminal   bool
		wantTitle  string
		wantBody   string
		wantDesk   string
		wantReply  string
		wantStderr string
	}{
		{
			name: "args", cmd: NoteCommand{Args: NoteArgs{Text: []string{"hello", "world"}}},
			wantBody: "hello world", wantDesk: fakedesklet.InboxID,
		},
		{name: "stdin", cmd: NoteCommand{Title: "Log", Args: NoteArgs{Text: []string{"-"}}}, stdin: "line 1\nline 2\n",
			wantTitle: "Log", wantBody: "line 1\nline 2\n", wantDesk: fakedesklet.InboxID},
		{name: "stdin from a terminal", cmd: NoteCommand{Args: NoteArgs{Text: []string{"-"}}}, stdin: "typed\n", terminal: true,
			wantBody: "typed\n", wantDesk: fakedesklet.InboxID,
			wantStderr: "Reading the note from stdin; end it with Ctrl-D (Ctrl-Z, Enter on Windows)\n"},
		{name: "args from a terminal", cmd: NoteCommand{Args: NoteArgs{Text: []string{"x"}}}, terminal: true, wantBody: "x",
			wantDesk: fakedesklet.InboxID},
		{
			name: "named desk", cmd: NoteCommand{Desk: "WORK", Args: NoteArgs{Text: []string{"x"}}},
			wantBody: "x", wantDesk: fakedesklet.WorkDeskID,
		},
		{name: "reply", cmd: NoteCommand{ReplyTo: orig.ID, Args: NoteArgs{Text: []string{"answer"}}}, wantBody: "answer",
			wantDesk: fakedesklet.InboxID, wantReply: orig.ID},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeAppend)
			c.JSON = true
			c.Stdin = strings.NewReader(tc.stdin)
			c.seams.terminal = func() bool { return tc.terminal }
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			it := decodeNote(t, stdout(c))
			assert.Equal(t, "note", it.Kind)
			assert.Equal(t, tc.wantTitle, it.Title)
			assert.Equal(t, tc.wantBody, it.Body)
			assert.Equal(t, tc.wantDesk, it.DeskID)
			if tc.wantReply != "" {
				require.NotNil(t, it.InReplyTo)
				assert.Equal(t, tc.wantReply, *it.InReplyTo)
			} else {
				assert.Nil(t, it.InReplyTo)
			}
			assert.Equal(t, tc.wantStderr, stderr(c))
		})
	}

	t.Run("version of", func(t *testing.T) {
		draft := srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Title: "draft", Body: "v1"})
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		cmd := &NoteCommand{Title: "draft", VersionOf: draft.ID, Summary: "shorter intro", Args: NoteArgs{Text: []string{"v2"}}}
		require.NoError(t, runCmd(c, cmd))
		it := decodeNote(t, stdout(c))
		stored, ok := srv.Item(it.ID)
		require.True(t, ok)
		assert.Equal(t, "shorter intro", stored.Summary)
		assert.NotEqual(t, draft.ID, it.ID)
		require.NotNil(t, it.VersionOf)
		assert.Equal(t, draft.ID, *it.VersionOf)
		assert.Equal(t, 2, it.Version)
		assert.Equal(t, fakedesklet.WorkDeskID, it.DeskID)
		assert.Equal(t, "v2", it.Body)
		assert.Empty(t, stderr(c))
	})

	t.Run("summary without version of", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		err := runCmd(c, &NoteCommand{Summary: "why", Args: NoteArgs{Text: []string{"x"}}})
		var fe *flags.Error
		require.ErrorAs(t, err, &fe)
		assert.Contains(t, fe.Message, "--summary only goes with --version-of")
		assert.Empty(t, stdout(c))
	})

	t.Run("human", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		require.NoError(t, runCmd(c, &NoteCommand{Title: "Plan", Args: NoteArgs{Text: []string{"body"}}}))
		assert.Regexp(t, `^ID\s+KIND\s+TITLE\s+DESK\nitm_\d+\s+note\s+Plan\s+dsk_1\n$`, stdout(c))
	})
}

func TestNoteCommand_Execute_openPipe(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	c.Stdin = r

	done := make(chan error, 1)
	go func() { done <- runCmd(c, &NoteCommand{Title: "only a title"}) }()
	select {
	case err := <-done:
		require.NoError(t, err)
		assert.Contains(t, stdout(c), "only a title")
	case <-time.After(time.Minute):
		t.Fatal("note read stdin without -")
	}
}

func TestNoteCommand_Execute_tooLong(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	c.Stdin = strings.NewReader(strings.Repeat("x", maxNoteBytes+1))
	require.ErrorContains(t, runCmd(c, &NoteCommand{Args: NoteArgs{Text: []string{"-"}}}), "the note is longer than 1024 KiB")

	c = loggedIn(t, srv, fakedesklet.ModeAppend)
	require.ErrorContains(t, runCmd(c, &NoteCommand{Args: NoteArgs{Text: []string{strings.Repeat("x", maxNoteBytes), "y"}}}),
		"the note is longer than 1024 KiB")

	c = loggedIn(t, srv, fakedesklet.ModeAppend)
	c.JSON = true
	c.Stdin = strings.NewReader(strings.Repeat("x", maxNoteBytes))
	require.NoError(t, runCmd(c, &NoteCommand{Args: NoteArgs{Text: []string{"-"}}}))
	assert.Len(t, decodeNote(t, stdout(c)).Body, maxNoteBytes)
}

func TestRun_noteEmpty(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	for _, args := range [][]string{{"note", " "}, {"note", "--title= "}} {
		var out, errOut bytes.Buffer
		code := Run(t.Context(), append([]string{"--config-dir", c.ConfigDir}, args...), strings.NewReader("ignored"),
			&out, &errOut, "test")
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out.String())
		assert.Contains(t, errOut.String(), "a note needs text or --title")
	}
	assert.Empty(t, srv.Requests())
}

func decodeNote(t *testing.T, s string) agentapi.Item {
	t.Helper()
	var it agentapi.Item
	require.NoError(t, json.Unmarshal([]byte(s), &it), s)
	return it
}
