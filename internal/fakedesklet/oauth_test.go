package fakedesklet

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_flow(t *testing.T) {
	s := New(t, Opts{ApproveAfterPolls: 2})

	var dc map[string]any
	status := postForm(t, s.URL()+"/oauth/device_authorization", url.Values{"client_id": {ClientID}}, &dc)
	require.Equal(t, http.StatusOK, status)
	assert.InDelta(t, 1, dc["interval"], 0)
	assert.Regexp(t, `^[B-Z]{4}-[B-Z]{4}$`, dc["user_code"])
	assert.Equal(t, s.URL()+"/app/connect/device#code="+dc["user_code"].(string), dc["verification_uri_complete"])
	assert.Equal(t, []string{dc["device_code"].(string)}, s.DeviceCodes())

	poll := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {dc["device_code"].(string)},
		"client_id":   {ClientID},
	}
	var tok map[string]any
	for range 2 {
		tok = nil
		require.Equal(t, http.StatusBadRequest, postForm(t, s.URL()+"/oauth/token", poll, &tok))
		assert.Equal(t, "authorization_pending", tok["error"])
	}
	tok = nil
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/token", poll, &tok))
	assert.Equal(t, "Bearer", tok["token_type"])
	assert.InDelta(t, 3600, tok["expires_in"], 0)
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)

	var used map[string]any
	require.Equal(t, http.StatusBadRequest, postForm(t, s.URL()+"/oauth/token", poll, &used))
	assert.Equal(t, "invalid_grant", used["error"])

	var desks struct {
		Mode  string           `json:"mode"`
		Desks []map[string]any `json:"desks"`
	}
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/desks", access, &desks))
	assert.Equal(t, ModeAppend, desks.Mode)
	require.Len(t, desks.Desks, 2)
	assert.Equal(t, InboxID, desks.Desks[0]["id"])
	assert.Equal(t, true, desks.Desks[0]["inbox"])
	assert.InDelta(t, 0, desks.Desks[0]["openCount"], 0)
	assert.Nil(t, desks.Desks[1]["openCount"])

	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {ClientID}}
	var rotated map[string]any
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/token", refreshForm, &rotated))
	assert.NotEqual(t, refresh, rotated["refresh_token"])
	assert.NotEqual(t, access, rotated["access_token"])
	var reused map[string]any
	require.Equal(t, http.StatusBadRequest, postForm(t, s.URL()+"/oauth/token", refreshForm, &reused))
	assert.Equal(t, "invalid_grant", reused["error"])
	assert.Equal(t, 2, s.RefreshGrants())

	newAccess := rotated["access_token"].(string)
	s.FailNext(http.MethodGet, APIPrefix+"/desks", http.StatusServiceUnavailable, `{"message":"down","code":0}`,
		map[string]string{"Retry-After": "1"})
	var failed map[string]any
	require.Equal(t, http.StatusServiceUnavailable, get(t, s.URL()+APIPrefix+"/desks", newAccess, &failed))
	assert.Equal(t, "down", failed["message"])
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/desks", newAccess, &desks))
}

func TestServer_deny(t *testing.T) {
	s := New(t, Opts{})
	var dc map[string]any
	postForm(t, s.URL()+"/oauth/device_authorization", url.Values{"client_id": {ClientID}}, &dc)
	s.Deny()
	var out map[string]any
	status := postForm(t, s.URL()+"/oauth/token", url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {dc["device_code"].(string)},
		"client_id":   {ClientID},
	}, &out)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "access_denied", out["error"])
	assert.Equal(t, "the request was denied", out["error_description"])
}

func TestServer_unknownClient(t *testing.T) {
	s := New(t, Opts{})
	var out map[string]any
	status := postForm(t, s.URL()+"/oauth/device_authorization", url.Values{"client_id": {"other"}}, &out)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "invalid_client", out["error"])
}

func TestServer_revoke(t *testing.T) {
	s := New(t, Opts{})
	access, refresh := s.IssueTokens(ModeRead)

	var desks map[string]any
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/desks", access, &desks))
	assert.Equal(t, ModeRead, desks["mode"])

	form := url.Values{"token": {refresh}, "token_type_hint": {"refresh_token"}, "client_id": {ClientID}}
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/revoke", form, nil))
	assert.Equal(t, []Revocation{{Token: refresh, Hint: "refresh_token"}}, s.Revocations())
	assert.Equal(t, http.StatusUnauthorized, get(t, s.URL()+APIPrefix+"/desks", access, nil))
}

func TestServer_ExpireAccess(t *testing.T) {
	s := New(t, Opts{})
	access, refresh := s.IssueTokens(ModeAppend)
	s.ExpireAccess()

	assert.False(t, s.CheckAccess(access))
	assert.Equal(t, http.StatusUnauthorized, get(t, s.URL()+APIPrefix+"/desks", access, nil))

	var tok map[string]any
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {ClientID}}
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/token", form, &tok))
	assert.True(t, s.CheckAccess(tok["access_token"].(string)))
}

func TestServer_RevokeRefresh(t *testing.T) {
	s := New(t, Opts{})
	access, refresh := s.IssueTokens(ModeAppend)
	s.RevokeRefresh()

	assert.False(t, s.CheckAccess(access))
	var tok map[string]any
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {ClientID}}
	require.Equal(t, http.StatusBadRequest, postForm(t, s.URL()+"/oauth/token", form, &tok))
	assert.Equal(t, "invalid_grant", tok["error"])
}
