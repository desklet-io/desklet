package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jessevdk/go-flags"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestLsCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	old := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	done := time.Now().UTC()
	oldNote := srv.AddItem(fakedesklet.Item{Title: "old note", CreatedAt: old})
	link := srv.AddItem(fakedesklet.Item{Kind: "link", Title: "a link", URL: new("https://example.com")})
	doneNote := srv.AddItem(fakedesklet.Item{Title: "done note", DoneAt: &done})
	work := srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Title: "work item"})

	tests := []struct {
		name  string
		cmd   LsCommand
		human bool
		want  []string
	}{
		{name: "inbox by default", human: true, want: []string{link.ID, oldNote.ID}},
		{name: "desk by name", cmd: LsCommand{Args: LsArgs{Desk: "work"}}, want: []string{work.ID}},
		{name: "kind", cmd: LsCommand{Kind: "link"}, want: []string{link.ID}},
		{name: "since duration", cmd: LsCommand{Since: "2h"}, want: []string{link.ID}},
		{name: "done only", cmd: LsCommand{Done: "only"}, want: []string{doneNote.ID}},
	}
	for _, tc := range tests {
		if tc.human {
			t.Run(tc.name+"/human", func(t *testing.T) {
				c := loggedIn(t, srv, fakedesklet.ModeRead)
				cmd := tc.cmd
				require.NoError(t, runCmd(c, &cmd))
				lines := strings.Split(strings.TrimSuffix(stdout(c), "\n"), "\n")
				require.Len(t, lines, len(tc.want)+1)
				assert.Regexp(t, `^ID\s+KIND\s+TITLE\s+AUTHOR\s+UPDATED$`, lines[0])
				for i, id := range tc.want {
					assert.True(t, strings.HasPrefix(lines[i+1], id+" "), lines[i+1])
					assert.Contains(t, lines[i+1], "Chrome on macOS")
				}
				assert.Empty(t, stderr(c))
			})
		}
		t.Run(tc.name+"/json", func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			c.JSON = true
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			page := decodePage(t, stdout(c))
			assert.Equal(t, tc.want, pageIDs(page))
			assert.Nil(t, page.NextCursor)
			assert.Empty(t, stderr(c))
		})
	}
}

func TestLsCommand_Execute_paging(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	first := srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Kind: "image", Title: "first.png"})
	second := srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Kind: "image", Title: "second.png"})
	srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Title: "a note"})

	c := loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &LsCommand{Kind: "image", Since: "2h", Limit: 1, Args: LsArgs{Desk: "Work"}}))
	assert.Contains(t, stdout(c), second.ID)
	assert.NotContains(t, stdout(c), first.ID)
	assert.Regexp(t, `^more: desklet ls Work --kind=image --since='\d{4}-\d\d-\d\dT\S+Z' --limit=1 --cursor=\S+\n$`, stderr(c))
	hint := strings.Fields(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(stderr(c)), "more: "), "'", ""))

	c = loggedIn(t, srv, fakedesklet.ModeRead)
	c.JSON = true
	require.NoError(t, runCmd(c, &LsCommand{Kind: "image", Limit: 1, Args: LsArgs{Desk: "Work"}}))
	page := decodePage(t, stdout(c))
	require.NotNil(t, page.NextCursor)
	assert.Contains(t, hint, "--cursor="+*page.NextCursor)
	assert.Empty(t, stderr(c))

	for _, asJSON := range []bool{true, false} {
		c = loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = asJSON
		require.NoError(t, runCmd(c, parseLs(t, c, hint[1:])))
		if asJSON {
			page = decodePage(t, stdout(c))
			assert.Equal(t, []string{first.ID}, pageIDs(page))
			assert.Nil(t, page.NextCursor)
		} else {
			lines := strings.Split(strings.TrimSuffix(stdout(c), "\n"), "\n")
			require.Len(t, lines, 2)
			assert.True(t, strings.HasPrefix(lines[1], first.ID+" "), lines[1])
		}
		assert.Empty(t, stderr(c))
	}

	c = loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &LsCommand{Limit: 1}))
	assert.Contains(t, stdout(c), "ID")
	assert.Empty(t, stderr(c))
}

func parseLs(t *testing.T, c Common, args []string) *LsCommand {
	t.Helper()
	var opts Options
	var parsed flags.Commander
	p := NewParser(&opts, &c)
	p.CommandHandler = func(cmd flags.Commander, _ []string) error {
		parsed = cmd
		return nil
	}
	_, err := p.ParseArgs(args)
	require.NoError(t, err)
	ls, ok := parsed.(*LsCommand)
	require.True(t, ok, "parsed %T", parsed)
	return ls
}

func TestLsCommand_Execute_human(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	srv.AddItem(fakedesklet.Item{Title: "\x1b[2J" + strings.Repeat("é", 70) + "\nnext"})

	c := loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &LsCommand{}))
	assert.NotContains(t, stdout(c), "\x1b")
	assert.Contains(t, stdout(c), "[2J"+strings.Repeat("é", 56)+"…")
	assert.Equal(t, 2, strings.Count(stdout(c), "\n"))
}

func TestLsCommand_Execute_moreHint(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	srv.AddItem(fakedesklet.Item{Title: "a"})
	srv.AddItem(fakedesklet.Item{Title: "b"})
	quoted := srv.AddDesk("Bob's desk")
	srv.AddItem(fakedesklet.Item{DeskID: quoted, Title: "c"})
	srv.AddItem(fakedesklet.Item{DeskID: quoted, Title: "d"})

	path := fakedesklet.APIPrefix + "/desks/" + fakedesklet.InboxID + "/items"
	inbox := fakedesklet.InboxID
	tests := []struct {
		name string
		cmd  LsCommand
		want string
	}{
		{
			name: "quote in the name", cmd: LsCommand{Limit: 1, Args: LsArgs{Desk: "Bob's desk"}},
			want: `more: desklet ls 'Bob'\''s desk' --limit=1 --cursor=MQ` + "\n",
		},
		{
			name: "done", cmd: LsCommand{Done: "include", Limit: 1},
			want: "more: desklet ls " + inbox + " --done=include --limit=1 --cursor=MQ\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			assert.Equal(t, tc.want, stderr(c))
		})
	}

	t.Run("no filters", func(t *testing.T) {
		srv.FailNext("GET", path, 200, `{"items":[],"nextCursor":"MQ"}`, nil)
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &LsCommand{}))
		assert.Equal(t, "more: desklet ls "+inbox+" --cursor=MQ\n", stderr(c))
	})

	const hostile = `{"items":[],"nextCursor":"abc$(touch x)"}`

	t.Run("hostile cursor", func(t *testing.T) {
		srv.FailNext("GET", path, 200, hostile, nil)
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &LsCommand{}))
		assert.Equal(t, "more: desklet ls "+fakedesklet.InboxID+" --cursor='abc$(touch x)'\n", stderr(c))
	})
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want string
	}{
		{in: "v1.2-rc", want: "v1.2-rc"},
		{in: "my desk", want: "'my desk'"},
		{in: "Bob's", want: `'Bob'\''s'`},
		{in: "$(rm -rf ~)", want: "'$(rm -rf ~)'"},
		{in: "a\x1b[31mb", want: "'a[31mb'"},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, shellQuote(tc.in))
		})
	}
}

func TestLsCommand_since(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		in, want, err string
	}{
		{in: "", want: ""},
		{in: "2h", want: "2026-09-28T10:00:00Z"},
		{in: "2026-09-01T08:00:00+02:00", want: "2026-09-01T06:00:00Z"},
		{in: "yesterday", err: `invalid --since "yesterday"`},
		{in: "-2h", err: "invalid --since"},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			cmd := LsCommand{Since: tc.in, now: func() time.Time { return now }}
			got, err := cmd.since()
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				flagsErr, ok := errors.AsType[*flags.Error](err)
				require.True(t, ok)
				assert.Equal(t, flags.ErrInvalidChoice, flagsErr.Type)
				return
			}
			require.NoError(t, err)
			if tc.want == "" {
				assert.Nil(t, got)
				return
			}
			assert.Equal(t, tc.want, got.UTC().Format(time.RFC3339))
		})
	}
}

func decodePage(t *testing.T, s string) agentapi.ItemPage {
	t.Helper()
	var page agentapi.ItemPage
	require.NoError(t, json.Unmarshal([]byte(s), &page), s)
	require.NotNil(t, page.Items)
	return page
}

func pageIDs(p agentapi.ItemPage) []string {
	ids := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		ids = append(ids, it.ID)
	}
	return ids
}
