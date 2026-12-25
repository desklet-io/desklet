package hostapi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/desklet-io/desklet/internal/httpx"
)

//go:generate go tool moq -skip-ensure -out mocks/token_source.go -pkg mocks . TokenSource

const (
	MinVersionHeader = "X-Desklet-Min-Version"
	SessionHeader    = "X-Desklet-Host-Session"

	basePath        = "/api/host/v1"
	callTimeout     = 60 * time.Second
	syncSlack       = 30 * time.Second
	maxErrorBody    = 64 << 10
	maxResponseBody = 4 << 20
)

var (
	ErrUnauthorized = errors.New("the computer is no longer connected to Desklet")
	ErrRunEnded     = errors.New("the run is no longer active")
	ErrRejected     = errors.New("rejected")
	ErrNotWaiting   = errors.New("the delivery no longer waits for this")
	ErrReplaced     = errors.New("another computer is signed in as this one")
)

type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Refresh(ctx context.Context, rejected string) (string, error)
}

const (
	RetryNo       = "no"
	RetryLater    = "later"
	RetryReauth   = "reauth"
	RetryUpdate   = "update"
	RetryReplaced = "replaced"
)

type APIError struct {
	Status     int
	Code       int
	Message    string
	Retry      string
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
	case e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests ||
		e.Status >= http.StatusInternalServerError:
		return RetryLater
	}
	return RetryNo
}

type UpdateRequiredError struct {
	Minimum string
}

func (e *UpdateRequiredError) Error() string {
	if e.Minimum == "" {
		return "Desklet needs a newer desklet on this computer"
	}
	return fmt.Sprintf("Desklet needs desklet %s or newer on this computer", e.Minimum)
}

type Opts struct {
	BaseURL   string
	Tokens    TokenSource
	HTTP      *http.Client
	UserAgent string
	Session   string
	Limiter   *rate.Limiter
	Accepted  func()
}

type Client struct {
	baseURL   string
	tokens    TokenSource
	http      *http.Client
	userAgent string
	session   string
	limiter   *rate.Limiter
	replaced  atomic.Bool
	accepted  func()
	once      sync.Once
}

func UserAgent(version string) string {
	return fmt.Sprintf("desklet/%s (%s; %s)", version, runtime.GOOS, runtime.GOARCH)
}

func NewSession() string {
	return NewSessionAt(time.Now())
}

func NewSessionAt(start time.Time) string {
	return fmt.Sprintf("%019d-%s", start.UnixNano(), rand.Text()[:16])
}

func New(opts Opts) *Client {
	c := &Client{
		baseURL:   strings.TrimRight(opts.BaseURL, "/") + basePath,
		tokens:    opts.Tokens,
		http:      opts.HTTP,
		userAgent: opts.UserAgent,
		session:   cmp.Or(opts.Session, NewSession()),
		limiter:   opts.Limiter,
		accepted:  opts.Accepted,
	}
	if c.http == nil {
		c.http = &http.Client{CheckRedirect: httpx.NoRedirect}
	}
	if c.limiter == nil {
		c.limiter = rate.NewLimiter(rate.Inf, 1)
	}
	return c
}

func (c *Client) PutState(ctx context.Context, s State) (StateResult, error) {
	var out StateResult
	if err := c.call(ctx, http.MethodPut, "/state", nil, s, &out, callTimeout); err != nil {
		return StateResult{}, fmt.Errorf("put state: %w", err)
	}
	return out, nil
}

func (c *Client) Sync(ctx context.Context, cursor int64, wait time.Duration) (SyncResult, error) {
	q := url.Values{
		"cursor": {strconv.FormatInt(cursor, 10)},
		"wait":   {strconv.Itoa(int(wait / time.Second))},
	}

	var out SyncResult
	if err := c.call(ctx, http.MethodGet, "/sync", q, nil, &out, wait+syncSlack); err != nil {
		return SyncResult{}, fmt.Errorf("sync: %w", err)
	}
	return out, nil
}

func (c *Client) Ack(ctx context.Context, acks []Ack) error {
	for len(acks) > 0 {
		n := min(len(acks), MaxAcks)
		body := struct {
			Acks []Ack `json:"acks"`
		}{acks[:n]}
		if err := c.call(ctx, http.MethodPost, "/commands/ack", nil, body, nil, callTimeout); err != nil {
			return fmt.Errorf("ack commands: %w", rejectedError(err))
		}
		acks = acks[n:]
	}
	return nil
}

func (c *Client) RunState(ctx context.Context, run string, req RunStateReq) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	if err := c.call(ctx, http.MethodPost, runPath(run, "state"), nil, req, &out, callTimeout); err != nil {
		return "", fmt.Errorf("post run state: %w", err)
	}
	return out.State, nil
}

func (c *Client) Events(ctx context.Context, run string, events []Event) (EventsResult, error) {
	body := struct {
		Events []Event `json:"events"`
	}{events}

	var out EventsResult
	if err := c.call(ctx, http.MethodPost, runPath(run, "events"), nil, body, &out, callTimeout); err != nil {
		return EventsResult{}, fmt.Errorf("post run events: %w", err)
	}
	return out, nil
}

func (c *Client) Request(ctx context.Context, run string, req RequestReq) (RequestResult, error) {
	var out RequestResult
	if err := c.call(ctx, http.MethodPost, runPath(run, "requests"), nil, req, &out, callTimeout); err != nil {
		return RequestResult{}, fmt.Errorf("post run request: %w", err)
	}
	return out, nil
}

func (c *Client) Withdraw(ctx context.Context, run, ref string) (RequestResult, error) {
	var out RequestResult
	if err := c.call(ctx, http.MethodPost, runPath(run, "requests/"+url.PathEscape(ref)+"/withdraw"), nil, nil, &out,
		callTimeout); err != nil {
		return RequestResult{}, fmt.Errorf("withdraw run request: %w", err)
	}
	return out, nil
}

func (c *Client) Changes(ctx context.Context, run string, req ChangesReq) (bool, error) {
	var out struct {
		Stored bool `json:"stored"`
	}
	err := c.call(ctx, http.MethodPost, runPath(run, "changes"), nil, req.normalized(), &out, callTimeout)
	if err != nil {
		return false, fmt.Errorf("post run changes: %w", reviewError(err))
	}
	return out.Stored, nil
}

func (c *Client) PutPatch(ctx context.Context, run string, patch []byte) error {
	r := request{method: http.MethodPut, path: runPath(run, "patch"), body: patch, contentType: "text/x-diff",
		timeout: callTimeout}
	err := c.send(ctx, r)
	if err != nil {
		return fmt.Errorf("put run patch: %w", reviewError(err))
	}
	return nil
}

func (c *Client) Report(ctx context.Context, run string, report json.RawMessage) (string, error) {
	var out struct {
		Report string `json:"report"`
	}
	r := request{method: http.MethodPost, path: runPath(run, "report"), body: report, contentType: "application/json",
		out: &out, timeout: callTimeout}
	err := c.send(ctx, r)
	if err != nil {
		return "", fmt.Errorf("post run report: %w", reviewError(err))
	}
	return out.Report, nil
}

func (c *Client) Copy(ctx context.Context, run string, req CopyReq) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	if err := c.call(ctx, http.MethodPost, runPath(run, "copy"), nil, req, &out, callTimeout); err != nil {
		return "", fmt.Errorf("post run copy: %w", reviewError(err))
	}
	return out.State, nil
}

func reviewError(err error) error {
	var ae *APIError
	switch {
	case !errors.As(err, &ae):
		return err
	case ae.Status == http.StatusConflict:
		return fmt.Errorf("%w: %w", ErrRunEnded, err)
	}
	return rejectedError(err)
}

func rejectedError(err error) error {
	var ae *APIError
	if errors.As(err, &ae) && ae.Class() == RetryNo {
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return err
}

func runPath(run, tail string) string {
	return "/runs/" + url.PathEscape(run) + "/" + tail
}

type request struct {
	method      string
	path        string
	query       url.Values
	body        []byte
	contentType string
	out         any
	raw         *[]byte
	maxRaw      int64
	timeout     time.Duration
}

func (c *Client) call(ctx context.Context, method, path string, query url.Values, in, out any,
	timeout time.Duration) error {
	r := request{method: method, path: path, query: query, contentType: "application/json", out: out, timeout: timeout}
	if in != nil {
		var err error
		if r.body, err = Marshal(in); err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
	}
	return c.send(ctx, r)
}

func (c *Client) send(ctx context.Context, r request) error {
	if c.replaced.Load() {
		return ErrReplaced
	}

	token, err := c.tokens.Token(ctx)
	if err != nil {
		return err
	}

	err = c.attempt(ctx, r, token)
	if !isUnauthorized(err) {
		return err
	}

	if token, err = c.tokens.Refresh(ctx, token); err != nil {
		return err
	}

	err = c.attempt(ctx, r, token)
	if isUnauthorized(err) {
		return ErrUnauthorized
	}
	return err
}

func isUnauthorized(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Class() == RetryReauth
}

func (c *Client) attempt(ctx context.Context, r request, token string) error {
	if err := c.limiter.Wait(ctx); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	u := c.baseURL + r.path
	if len(r.query) > 0 {
		u += "?" + r.query.Encode()
	}

	var rd io.Reader
	if r.body != nil {
		rd = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u, rd)
	if err != nil {
		return fmt.Errorf("build request: %w", httpx.StripURL(err))
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set(SessionHeader, c.session)
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	if r.body != nil {
		req.Header.Set("Content-Type", r.contentType)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return httpx.StripURL(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUpgradeRequired {
		httpx.Drain(resp.Body)
		return &UpdateRequiredError{Minimum: strings.TrimSpace(resp.Header.Get(MinVersionHeader))}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := decodeError(resp)
		if e.Class() == RetryReplaced {
			c.replaced.Store(true)
			return ErrReplaced
		}
		return e
	}
	if c.accepted != nil {
		c.once.Do(c.accepted)
	}

	if r.raw != nil {
		return readRaw(resp.Body, r.maxRaw, r.raw)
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

func readRaw(body io.Reader, limit int64, out *[]byte) error {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return fmt.Errorf("read response: %w", httpx.StripURL(err))
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("read response: over %d bytes", limit)
	}
	*out = data
	return nil
}

func decodeError(resp *http.Response) *APIError {
	e := &APIError{Status: resp.StatusCode, RetryAfter: httpx.ParseRetryAfter(resp.Header.Get("Retry-After"))}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))

	var je struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
		Retry   string `json:"retry"`
	}
	if json.Unmarshal(body, &je) == nil && je.Message != "" {
		e.Code, e.Message, e.Retry = je.Code, je.Message, je.Retry
		return e
	}

	e.Message = http.StatusText(resp.StatusCode)
	excerpt := httpx.Excerpt(body)
	if excerpt != "" {
		e.Message += ": " + excerpt
	}
	return e
}
