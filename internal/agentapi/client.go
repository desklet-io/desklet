package agentapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/httpx"
)

//go:generate go tool moq -skip-ensure -out mocks/token_source.go -pkg mocks . TokenSource

const (
	CodeNotFound         = 3
	CodeActionRejected   = 5
	CodeRateLimited      = 6
	CodeInvalidToken     = 9
	CodeLimitReached     = 11
	CodeReadOnly         = 13
	CodeUploadIncomplete = 14
	CodeUploadFailed     = 15
	CodeReadMode         = 16
)

const (
	callTimeout      = 60 * time.Second
	maxRateWait      = 60 * time.Second
	maxAttempts      = 3
	maxBackoff       = 8 * time.Second
	maxErrorBody     = 64 << 10
	maxResponseBody  = 16 << 20
	idempotencyBytes = 16
)

type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Refresh(ctx context.Context, rejected string) (string, error)
}

const (
	RetryNo     = "no"
	RetryLater  = "later"
	RetryReauth = "reauth"
	RetryUpdate = "update"
)

type APIError struct {
	Status     int
	Code       int
	Message    string
	Retry      string
	Limit      string
	Max        int64
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("status %d: %s", e.Status, e.Message)
}

func (e *APIError) Class() string {
	switch {
	case e.Retry != "":
		return e.Retry
	case e.Status == http.StatusUnauthorized:
		return RetryReauth
	case e.Status == http.StatusUpgradeRequired:
		return RetryUpdate
	case e.Status == http.StatusTooManyRequests || transientStatus(e):
		return RetryLater
	}
	return RetryNo
}

func DecodeError(resp *http.Response) *APIError {
	e := &APIError{Status: resp.StatusCode, RetryAfter: httpx.ParseRetryAfter(resp.Header.Get("Retry-After"))}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var je struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
		Retry   string `json:"retry"`
		Limit   string `json:"limit"`
		Max     int64  `json:"max"`
	}
	if json.Unmarshal(body, &je) == nil && je.Message != "" {
		e.Code, e.Message, e.Retry, e.Limit, e.Max = je.Code, je.Message, je.Retry, je.Limit, je.Max
		return e
	}
	e.Message = http.StatusText(resp.StatusCode)
	excerpt := httpx.Excerpt(body)
	if excerpt != "" {
		e.Message += ": " + excerpt
	}
	return e
}

type Opts struct {
	BaseURL string
	Tokens  TokenSource
	HTTP    *http.Client
	OnWait  func(d time.Duration, reason string)
	Sleep   func(ctx context.Context, d time.Duration) error
}

type Client struct {
	baseURL      string
	tokens       TokenSource
	http         *http.Client
	onWait       func(time.Duration, string)
	sleep        func(ctx context.Context, d time.Duration) error
	downloadIdle time.Duration
}

func New(opts Opts) *Client {
	c := &Client{
		baseURL:      strings.TrimRight(opts.BaseURL, "/"),
		tokens:       opts.Tokens,
		http:         opts.HTTP,
		onWait:       opts.OnWait,
		sleep:        httpx.Sleep,
		downloadIdle: DownloadIdle,
	}
	if c.http == nil {
		c.http = &http.Client{CheckRedirect: httpx.NoRedirect}
	}
	if c.onWait == nil {
		c.onWait = func(time.Duration, string) {}
	}
	if opts.Sleep != nil {
		c.sleep = opts.Sleep
	}
	return c
}

type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

type callOpts struct {
	key      string
	retryFor time.Duration
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	return c.call(ctx, method, path, query, in, out, callOpts{})
}

func (c *Client) call(ctx context.Context, method, path string, query url.Values, in, out any, opts callOpts) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
	}
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	key := opts.key
	if key == "" && method == http.MethodPost {
		key = newIdempotencyKey()
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return err
	}

	r := request{method: method, url: u, body: body, key: key, out: out}
	s := retryState{opts: opts, start: time.Now()}
	for {
		err := c.attempt(ctx, r, token)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return unwrapTransport(err)
		}

		if s.refresh(err) {
			if token, err = c.tokens.Refresh(ctx, token); err != nil {
				return err
			}
			continue
		}

		wait, notice, ok := s.next(err)
		if !ok {
			return unwrapTransport(err)
		}
		if notice != "" {
			c.onWait(wait, notice)
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return serr
		}
	}
}

type retryState struct {
	opts       callOpts
	start      time.Time
	slept      time.Duration
	retries    int
	refreshed  bool
	rateWaited bool
}

func (s *retryState) refresh(err error) bool {
	var ae *APIError
	if s.refreshed || !errors.As(err, &ae) || ae.Class() != RetryReauth {
		return false
	}
	s.refreshed = true
	return true
}

func (s *retryState) next(err error) (wait time.Duration, notice string, ok bool) {
	var ae *APIError
	var te *transportError
	isAPI := errors.As(err, &ae)

	if isAPI && ae.Status == http.StatusTooManyRequests && !s.rateWaited {
		wait = ae.RetryAfter
		if wait == 0 {
			wait = time.Second
		}
		if wait > maxRateWait {
			return 0, "", false
		}
		s.rateWaited = true
		return wait, "rate limited", true
	}

	transient := errors.As(err, &te) || isAPI && ae.Status != http.StatusTooManyRequests &&
		(ae.Class() == RetryLater || s.opts.retryFor > 0 && ae.Status >= 500)
	if !transient {
		return 0, "", false
	}

	wait = backoff(s.retries)
	if isAPI && ae.Status == http.StatusConflict {
		wait = max(ae.RetryAfter, time.Second)
	}
	if s.opts.retryFor > 0 {
		ok = max(time.Since(s.start), s.slept)+wait <= s.opts.retryFor
	} else {
		ok = s.retries < maxAttempts-1
	}
	if !ok {
		return 0, "", false
	}

	s.retries++
	s.slept += wait
	return wait, "", true
}

type request struct {
	method string
	url    string
	body   []byte
	key    string
	out    any
}

func (c *Client) attempt(ctx context.Context, r request, token string) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if r.body != nil {
		rd = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, r.url, rd)
	if err != nil {
		return fmt.Errorf("build request: %w", httpx.StripURL(err))
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if r.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.key != "" {
		req.Header.Set("Idempotency-Key", r.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &transportError{err: httpx.StripURL(err)}
	}
	defer resp.Body.Close()

	if loc, ok := r.out.(*redirect); ok {
		return loc.read(resp)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return DecodeError(resp)
	}
	if r.out == nil {
		httpx.Drain(resp.Body)
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(r.out); err != nil {
		return fmt.Errorf("decode response: %w", httpx.StripURL(err))
	}
	return nil
}

func unwrapTransport(err error) error {
	var te *transportError
	if errors.As(err, &te) {
		return te.err
	}
	return err
}

func transientStatus(e *APIError) bool {
	switch e.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusConflict:
		return e.Code == CodeActionRejected
	}
	return false
}

func backoff(retry int) time.Duration {
	return min(time.Second<<retry, maxBackoff)
}

func newIdempotencyKey() string {
	b := make([]byte, idempotencyBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func Loopback(host string) bool {
	if h := strings.ToLower(host); h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func SecureURL(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		return Loopback(u.Hostname())
	}
	return false
}
