package fakedesklet

import (
	"crypto/rand"
	"net/http"
	"slices"
	"time"
)

type deviceRequest struct {
	userCode string
	mode     string
	scope    string
	polls    int
	expires  time.Time

	reconnect string
}

func (s *Server) SwitchAccount() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.hosts {
		h.secret = ""
	}
}

func (s *Server) Deny() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.denied = true
}

func (s *Server) IssueTokens(mode string) (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.newConnection(mode)
	return c.access, c.refresh
}

func (s *Server) CheckAccess(tok string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connByAccess(tok) != nil
}

func (s *Server) ExpireAccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.access = "at_" + randomHex()
	}
}

func (s *Server) RevokeRefresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.revoked = true
	}
	s.notify()
}

func (s *Server) DeviceCodes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deviceCodes)
}

func (s *Server) RefreshGrants() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshGrants
}

func (s *Server) Revocations() []Revocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.revocations)
}

func (s *Server) Reconnects() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reconnects)
}

func (s *Server) deviceAuthorization(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("client_id") != ClientID {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "unknown client")
		return
	}
	scope := r.PostFormValue("scope")
	if scope != "" && scope != HostScope {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "unknown scope")
		return
	}

	s.mu.Lock()
	rc := r.PostFormValue("reconnect")
	if rc != "" {
		s.reconnects = append(s.reconnects, rc)
	}
	code, user := "dc_"+randomHex(), userCode()
	s.devices[code] = &deviceRequest{userCode: user, mode: s.opts.Mode, scope: scope, expires: time.Now().Add(deviceTTL),
		reconnect: rc}
	s.deviceCodes = append(s.deviceCodes, code)
	s.mu.Unlock()
	verify := s.api.URL + "/app/connect/device"
	complete := verify + "#code=" + user
	if scope == HostScope {
		complete = ""
	}
	writeJSON(w, http.StatusOK, struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete,omitempty"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}{code, user, verify, complete, int(deviceTTL.Seconds()), 1})
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("client_id") != ClientID {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "unknown client")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.PostFormValue("grant_type") {
	case "urn:ietf:params:oauth:grant-type:device_code":
		s.deviceGrant(w, r.PostFormValue("device_code"))
	case "refresh_token":
		s.refreshGrants++
		c := s.connByRefresh(r.PostFormValue("refresh_token"))
		if c == nil {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is invalid")
			return
		}
		c.access, c.refresh = "at_"+randomHex(), "rt_"+randomHex()
		writeToken(w, c, "", false)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
	}
}

func (s *Server) deviceGrant(w http.ResponseWriter, code string) {
	d, ok := s.devices[code]
	switch {
	case !ok:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "unknown device code")
	case time.Now().After(d.expires):
		delete(s.devices, code)
		oauthError(w, http.StatusBadRequest, "expired_token", "")
	case s.denied:
		delete(s.devices, code)
		oauthError(w, http.StatusBadRequest, "access_denied", "the request was denied")
	case d.polls < s.opts.ApproveAfterPolls:
		d.polls++
		oauthError(w, http.StatusBadRequest, "authorization_pending", "")
	default:
		delete(s.devices, code)
		if d.scope == HostScope {
			h, reconnected := s.connectHost(d.reconnect)
			writeToken(w, h.conn, h.secret, reconnected)
			return
		}
		writeToken(w, s.newConnection(d.mode), "", false)
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("client_id") != ClientID {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "unknown client")
		return
	}
	tok := r.PostFormValue("token")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revocations = append(s.revocations, Revocation{Token: tok, Hint: r.PostFormValue("token_type_hint")})
	for _, c := range s.conns {
		if !c.revoked && (c.refresh == tok || c.access == tok) {
			c.revoked = true
		}
	}
	s.notify()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) newConnection(mode string) *connection {
	c := &connection{id: s.nextID("agt"), mode: mode, access: "at_" + randomHex(), refresh: "rt_" + randomHex()}
	s.conns = append(s.conns, c)
	return c
}

func (s *Server) connByAccess(tok string) *connection {
	for _, c := range s.conns {
		if !c.revoked && c.access == tok {
			return c
		}
	}
	return nil
}

func (s *Server) connByRefresh(tok string) *connection {
	for _, c := range s.conns {
		if !c.revoked && c.refresh == tok {
			return c
		}
	}
	return nil
}

func (s *Server) connectHost(secret string) (h *host, reconnected bool) {
	for _, known := range s.hosts {
		if secret != "" && known.secret == secret {
			h = known
		}
	}

	reconnected = h != nil
	if reconnected {
		h.conn = s.newConnection("")
		h.conn.host, h.session = h, ""
	} else {
		h = s.newHost()
	}
	h.secret = "rc_" + randomHex()
	return h, reconnected
}

func writeToken(w http.ResponseWriter, c *connection, reconnect string, reconnected bool) {
	scope := ""
	if c.host != nil {
		scope = HostScope
	}
	writeJSON(w, http.StatusOK, struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
		Scope        string `json:"scope,omitempty"`
		Reconnect    string `json:"reconnect,omitempty"`
		Reconnected  bool   `json:"reconnected,omitempty"`
	}{c.access, "Bearer", int(accessTTL.Seconds()), c.refresh, scope, reconnect, reconnected})
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, struct {
		Error       string `json:"error"`
		Description string `json:"error_description,omitempty"`
	}{code, description})
}

func userCode() string {
	const letters = "BCDFGHJKLMNPQRSTVWXZ"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b[:4]) + "-" + string(b[4:])
}
