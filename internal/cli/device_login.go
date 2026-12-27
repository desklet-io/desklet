package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/oauth"
)

type deviceLogin struct {
	server, scope, again string
	reconnect            string
	noBrowser            bool
	note                 string
}

func (c Common) authorize(d deviceLogin) (oauth.Token, error) {
	oc := c.oauthClient(d.server)
	dc, err := oc.DeviceAuthorize(c.Ctx, d.scope, d.reconnect)
	if err != nil {
		return oauth.Token{}, err
	}

	link := dc.VerificationURIComplete
	if d.scope == hostScope || link == "" {
		link = dc.VerificationURI
	}
	opened := !d.noBrowser && c.openBrowser(link, d.server)

	p := c.printer()
	switch {
	case d.scope != hostScope:
		p.info("Open %s and check that it shows %s", clean(link), clean(dc.UserCode))
	case opened:
		p.info("\nType this code on the page that opens (%s):\n\n    %s\n", clean(link), clean(dc.UserCode))
	default:
		p.info("\nOpen this page: %s\nType this code on it:\n\n    %s\n", clean(link), clean(dc.UserCode))
	}
	if d.note != "" {
		p.info("%s", d.note)
	}

	tok, err := oc.PollToken(c.Ctx, dc)
	switch {
	case errors.Is(err, oauth.ErrExpired):
		return oauth.Token{}, fmt.Errorf("the code expired, %s", d.again)
	case errors.Is(err, oauth.ErrDenied):
		if oe, ok := errors.AsType[*oauth.Error](err); ok && oe.Description != "" {
			return oauth.Token{}, fmt.Errorf("the request was denied: %s", oe.Description)
		}
		return oauth.Token{}, errors.New("the request was denied")
	case err != nil:
		return oauth.Token{}, err
	}
	return tok, nil
}

func (c Common) replaceCredentials(st *credentials.Store, srv string, tok oauth.Token) error {
	old, err := saveCredentials(c, st, credentials.Credentials{
		Server: srv, AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresAt: tok.Expiry(time.Now()),
		Reconnect: tok.Reconnect,
	})
	if err != nil {
		return err
	}

	if old.RefreshToken != "" && old.RefreshToken != tok.RefreshToken && old.Server != "" {
		if err := c.oauthClient(old.Server).Revoke(c.Ctx, old.RefreshToken); err != nil {
			c.printer().info("warning: could not revoke the previous connection at %s: %v", old.Server, err)
		}
	}
	return nil
}
