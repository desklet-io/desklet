package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestSearchCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	review := srv.AddItem(fakedesklet.Item{Title: "landing review", Body: "hero copy"})
	link := srv.AddItem(fakedesklet.Item{DeskID: fakedesklet.WorkDeskID, Kind: "link", Title: "landing docs",
		URL: new("https://example.com")})
	side := srv.AddDesk("Side")
	other := srv.AddItem(fakedesklet.Item{DeskID: side, Title: "landing sketch"})

	tests := []struct {
		name  string
		cmd   SearchCommand
		human bool
		want  []string
	}{
		{
			name: "every desk", cmd: SearchCommand{Args: SearchArgs{Query: []string{"landing"}}}, human: true,
			want: []string{other.ID, link.ID, review.ID},
		},
		{name: "kind", cmd: SearchCommand{Kind: "link", Args: SearchArgs{Query: []string{"landing"}}}, want: []string{link.ID}},
		{name: "limit", cmd: SearchCommand{Limit: 1, Args: SearchArgs{Query: []string{"landing"}}}, want: []string{other.ID}},
		{name: "empty", cmd: SearchCommand{Args: SearchArgs{Query: []string{"nothing"}}}, human: true, want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name+"/json", func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			c.JSON = true
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			var got struct {
				Items []agentapi.Item `json:"items"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
			require.NotNil(t, got.Items)
			assert.Equal(t, tc.want, pageIDs(agentapi.ItemPage{Items: got.Items}))
			assert.Empty(t, stderr(c))
		})
		if !tc.human {
			continue
		}
		t.Run(tc.name+"/human", func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			if len(tc.want) == 0 {
				assert.Empty(t, stdout(c))
				assert.Equal(t, "No items found.\n", stderr(c))
				return
			}
			lines := strings.Split(strings.TrimSuffix(stdout(c), "\n"), "\n")
			require.Len(t, lines, len(tc.want)+1)
			assert.Regexp(t, `^ID\s+KIND\s+TITLE\s+AUTHOR\s+UPDATED$`, lines[0])
			for i, id := range tc.want {
				assert.True(t, strings.HasPrefix(lines[i+1], id+" "), lines[i+1])
			}
			assert.Empty(t, stderr(c))
		})
	}

	t.Run("query sent once, desks resolved", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		c.JSON = true
		require.NoError(t, runCmd(c, &SearchCommand{Desks: []string{"Side", "Work"}, Args: SearchArgs{Query: []string{"ab", "cd"}}}))
		reqs := srv.Requests()
		last := reqs[len(reqs)-1]
		assert.Equal(t, fakedesklet.APIPrefix+"/search", last.Path)
		assert.Equal(t, "desk="+side+"&desk="+fakedesklet.WorkDeskID+"&q=ab+cd", last.Query)
	})

	t.Run("a blank query is a usage error", func(t *testing.T) {
		before := len(srv.Requests())
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		err := runCmd(c, &SearchCommand{Args: SearchArgs{Query: []string{" "}}})
		flagsErr, ok := errors.AsType[*flags.Error](err)
		require.True(t, ok, "want a usage error, got %v", err)
		assert.Equal(t, flags.ErrRequired, flagsErr.Type)
		assert.Equal(t, "a search query is required", flagsErr.Message)
		assert.Len(t, srv.Requests(), before)
	})
}

func runArgs(t *testing.T, srv *fakedesklet.Server, mode string, args ...string) (code int, out, errOut string) {
	t.Helper()
	c := loggedIn(t, srv, mode)
	var o, e bytes.Buffer
	code = Run(t.Context(), append([]string{"--config-dir", c.ConfigDir}, args...), strings.NewReader(""), &o, &e, "test")
	return code, o.String(), e.String()
}
