package cli

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestCommon_authorize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		token string
		err   string
	}{
		{name: "expired", token: `{"error":"expired_token"}`, err: "the code expired, run `desklet again` again"},
		{name: "denied", token: `{"error":"access_denied"}`, err: "the request was denied"},
		{name: "denied with a description", token: `{"error":"access_denied","error_description":"the trial allows 3 agents"}`,
			err: "the request was denied: the trial allows 3 agents"},
		{name: "success"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			if tc.token != "" {
				srv.FailNext(http.MethodPost, "/oauth/token", http.StatusBadRequest, tc.token, nil)
			}
			c := loginCommon(t, srv, t.TempDir())
			c.seams.openURL = func(string) error {
				t.Error("--no-browser opened a page")
				return nil
			}

			tok, err := c.authorize(deviceLogin{server: srv.URL(), again: "run `desklet again` again", noBrowser: true,
				note: "a note for the person"})

			assert.Contains(t, stderr(c), "check that it shows")
			assert.Contains(t, stderr(c), "a note for the person\n")
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.NotEmpty(t, tok.RefreshToken)
		})
	}
}
