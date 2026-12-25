package mcpproxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"golang.org/x/oauth2"

	"github.com/desklet-io/desklet/internal/credentials"
)

type tokenHandler struct {
	tokens *credentials.TokenSource
}

func NewAuth(tokens *credentials.TokenSource) auth.OAuthHandler {
	return &tokenHandler{tokens: tokens}
}

func (h *tokenHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	return tokenFunc(func() (*oauth2.Token, error) {
		tok, err := h.tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		return &oauth2.Token{AccessToken: tok, TokenType: "Bearer"}, nil
	}), nil
}

func (h *tokenHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("desklet answered %s", resp.Status)
	}

	rejected, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if _, err := h.tokens.Refresh(ctx, rejected); err != nil {
		return fmt.Errorf("refresh the sign-in: %w", err)
	}
	return nil
}

type tokenFunc func() (*oauth2.Token, error)

func (f tokenFunc) Token() (*oauth2.Token, error) { return f() }
