package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/httpx"
)

const (
	clientID = "desklet-cli"

	deviceGrant      = "urn:ietf:params:oauth:grant-type:device_code"
	defaultInterval  = 5 * time.Second
	defaultExpiresIn = 10 * time.Minute
	slowDownStep     = 5 * time.Second
	maxErrorBody     = 64 << 10
	maxTokenBody     = 1 << 20
	callTimeout      = 60 * time.Second
)

var (
	ErrExpired      = errors.New("device code expired")
	ErrDenied       = errors.New("access denied")
	ErrInvalidGrant = errors.New("invalid grant")
)

type Error struct {
	Status      int
	Code        string
	Description string
	RetryAfter  time.Duration
}

func (e *Error) Error() string {
	switch {
	case e.Code != "" && e.Description != "":
		return fmt.Sprintf("%s: %s", e.Code, e.Description)
	case e.Code != "":
		return e.Code
	case e.Description != "":
		return fmt.Sprintf("status %d: %s", e.Status, e.Description)
	default:
		return fmt.Sprintf("status %d", e.Status)
	}
}

func (e *Error) Unwrap() error {
	switch e.Code {
	case "access_denied":
		return ErrDenied
	case "expired_token":
		return ErrExpired
	case "invalid_grant":
		return ErrInvalidGrant
	}
	return nil
}

type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type Token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Reconnect    string `json:"reconnect,omitempty"`
	Reconnected  bool   `json:"reconnected,omitempty"`
}

func (t Token) Expiry(now time.Time) time.Time {
	return now.Add(time.Duration(t.ExpiresIn) * time.Second)
}

type Opts struct {
	BaseURL string
	HTTP    *http.Client
	Wait    func(ctx context.Context, d time.Duration) error
}

type Client struct {
	baseURL     string
	http        *http.Client
	wait        func(ctx context.Context, d time.Duration) error
	callTimeout time.Duration
}

func New(opts Opts) *Client {
	c := &Client{
		baseURL:     strings.TrimRight(opts.BaseURL, "/"),
		http:        opts.HTTP,
		wait:        opts.Wait,
		callTimeout: callTimeout,
	}
	if c.http == nil {
		c.http = &http.Client{CheckRedirect: httpx.NoRedirect}
	}
	if c.wait == nil {
		c.wait = httpx.Sleep
	}
	return c
}

func (c *Client) DeviceAuthorize(ctx context.Context, scope, reconnect string) (DeviceCode, error) {
	form := url.Values{"client_id": {clientID}}
	if scope != "" {
		form.Set("scope", scope)
	}
	if reconnect != "" {
		form.Set("reconnect", reconnect)
	}

	var dc DeviceCode
	if err := c.post(ctx, "/oauth/device_authorization", form, &dc); err != nil {
		return DeviceCode{}, fmt.Errorf("device authorization: %w", err)
	}
	return dc, nil
}

func (c *Client) PollToken(ctx context.Context, dc DeviceCode) (Token, error) {
	interval := time.Duration(dc.Interval) * time.Second
	if interval <= 0 {
		interval = defaultInterval
	}
	expiresIn := time.Duration(dc.ExpiresIn) * time.Second
	if expiresIn <= 0 {
		expiresIn = defaultExpiresIn
	}
	form := url.Values{"grant_type": {deviceGrant}, "device_code": {dc.DeviceCode}, "client_id": {clientID}}

	start := time.Now()
	var waited time.Duration
	wait := interval
	for {
		// waited covers an injected Wait that does not sleep; the wall clock covers slow requests
		if wait >= expiresIn-max(waited, time.Since(start)) {
			return Token{}, ErrExpired
		}
		if err := c.wait(ctx, wait); err != nil {
			return Token{}, err
		}
		waited += wait
		wait = interval

		var tok Token
		pctx, pcancel := context.WithDeadline(ctx, start.Add(expiresIn))
		err := c.post(pctx, "/oauth/token", form, &tok)
		pcancel()
		if err == nil {
			return tok, nil
		}
		if ctx.Err() != nil {
			return Token{}, ctx.Err()
		}
		var oe *Error
		switch {
		case errors.As(err, new(*url.Error)):
		case !errors.As(err, &oe):
			return Token{}, fmt.Errorf("poll token: %w", err)
		case oe.Status >= http.StatusInternalServerError || oe.Status == http.StatusTooManyRequests:
			wait = max(interval, oe.RetryAfter)
		case oe.Code == "authorization_pending":
		case oe.Code == "slow_down":
			interval += slowDownStep
			wait = interval
		default:
			return Token{}, fmt.Errorf("poll token: %w", oe)
		}
	}
}

func (c *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {clientID}}
	var tok Token
	if err := c.post(ctx, "/oauth/token", form, &tok); err != nil {
		return Token{}, fmt.Errorf("refresh token: %w", err)
	}
	return tok, nil
}

func (c *Client) Revoke(ctx context.Context, refreshToken string) error {
	form := url.Values{"token": {refreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {clientID}}
	if err := c.post(ctx, "/oauth/revoke", form, nil); err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	return nil
}

func (c *Client) post(ctx context.Context, path string, form url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return parseError(resp)
	}
	if out == nil {
		httpx.Drain(resp.Body)
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenBody)).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func parseError(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode, RetryAfter: httpx.ParseRetryAfter(resp.Header.Get("Retry-After"))}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var oe struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &oe) == nil && oe.Error != "" {
		e.Code, e.Description = oe.Error, oe.Description
		return e
	}
	e.Description = httpx.Excerpt(body)
	return e
}
