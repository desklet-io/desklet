package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

type command interface {
	CommonSetter
	flags.Commander
}

func runCmd(c Common, cmd command) error {
	cmd.SetCommon(c)
	return cmd.Execute(nil)
}

func TestDesksCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	srv.AddItem(fakedesklet.Item{Title: "open"})
	srv.AddDesk("Side \x1b[31mproject")

	t.Run("human", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &DesksCommand{}))
		assert.Equal(t, "ID     NAME              OPEN\n"+
			"dsk_1  Inbox (inbox)     1\n"+
			"dsk_2  Work              \n"+
			"dsk_4  Side [31mproject  \n"+
			"mode: read\n", stdout(c))
		assert.Empty(t, stderr(c))
	})

	t.Run("json", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeAppend)
		c.JSON = true
		require.NoError(t, runCmd(c, &DesksCommand{}))
		var got agentapi.DeskList
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
		assert.Equal(t, "append", got.Mode)
		require.Len(t, got.Desks, 3)
		assert.True(t, got.Desks[0].Inbox)
		require.NotNil(t, got.Desks[0].OpenCount)
		assert.Equal(t, 1, *got.Desks[0].OpenCount)
		assert.Nil(t, got.Desks[1].OpenCount)
		assert.Contains(t, stdout(c), `"openCount": null`)
		assert.Empty(t, stderr(c))
	})
}

func TestRun_desksRefreshRejected(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	dir := t.TempDir()
	access, refresh := srv.IssueTokens(fakedesklet.ModeRead)
	require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{
		Server: srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(-time.Hour),
	}))
	srv.FailNext(http.MethodPost, "/oauth/token", http.StatusBadRequest,
		`{"error":"invalid_grant","error_description":"the refresh token is invalid"}`, nil)

	var out, errOut bytes.Buffer
	code := run(&Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Version: "test"}, []string{"--config-dir", dir, "desks"})
	assert.Equal(t, 1, code)
	assert.Empty(t, out.String())
	assert.Equal(t, "error: the connection was revoked or expired\nhint: run `desklet login`\n", errOut.String())
	for _, r := range srv.Requests() {
		assert.NotEqual(t, fakedesklet.APIPrefix+"/desks", r.Path)
	}
}
