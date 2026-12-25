package share

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/httpx"
)

const (
	codeWords       = 4
	maxResponseBody = 1 << 20
	callTimeout     = 60 * time.Second
)

func Normalize(code string) (string, error) {
	words := strings.FieldsFunc(strings.ToLower(code), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) || r == '.' || r == ','
	})
	if len(words) != codeWords {
		return "", errors.New("a share code is 4 words")
	}
	return strings.Join(words, "-"), nil
}

func ParseLink(s string) (origin, token string, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || !agentapi.SecureURL(u) || u.Host == "" || u.User != nil {
		return "", "", false
	}
	if path := strings.Trim(u.Path, "/"); path != "r" && path != "app/r" {
		return "", "", false
	}
	frag, err := url.ParseQuery(u.Fragment)
	if err != nil || frag.Get("t") == "" {
		return "", "", false
	}
	return u.Scheme + "://" + u.Host, frag.Get("t"), true
}

type Secret struct {
	Code  string
	Token string
}

type Item struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Size  int64  `json:"size"`
	MIME  string `json:"mime"`
}

type Redemption struct {
	Items     []Item    `json:"items"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Opts struct {
	BaseURL string
	HTTP    *http.Client
}

type Client struct {
	baseURL     string
	http        *http.Client
	callTimeout time.Duration
	idle        time.Duration
}

func New(opts Opts) *Client {
	c := &Client{
		baseURL: strings.TrimRight(opts.BaseURL, "/"), http: opts.HTTP, callTimeout: callTimeout, idle: agentapi.DownloadIdle,
	}
	if c.http == nil {
		c.http = &http.Client{CheckRedirect: httpx.NoRedirect}
	}
	return c
}

type secretReq struct {
	Code   string `json:"code,omitempty"`
	Token  string `json:"token,omitempty"`
	ItemID string `json:"itemId,omitempty"`
}

func (c *Client) Redeem(ctx context.Context, s Secret) (Redemption, error) {
	var out Redemption
	if err := c.post(ctx, "/api/share/open", secretReq{Code: s.Code, Token: s.Token}, &out); err != nil {
		return Redemption{}, fmt.Errorf("open the share: %w", err)
	}
	return out, nil
}

func (c *Client) ItemURL(ctx context.Context, s Secret, itemID string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if err := c.post(ctx, "/api/share/download", secretReq{Code: s.Code, Token: s.Token, ItemID: itemID}, &out); err != nil {
		return "", fmt.Errorf("share download: %w", err)
	}
	if out.URL == "" {
		return "", errors.New("share download: empty url")
	}
	return out.URL, nil
}

func (c *Client) Open(ctx context.Context, u string, size int64) (io.ReadCloser, error) {
	if pu, err := url.Parse(u); err != nil || !agentapi.SecureURL(pu) {
		return nil, errors.New("open shared file: the storage link is not https")
	}

	octx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(octx, http.MethodGet, u, http.NoBody)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open shared file: %w", httpx.StripURL(err))
	}
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := c.http.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open shared file: %w", httpx.StripURL(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		httpx.Drain(resp.Body)
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("open shared file: storage status %d", resp.StatusCode)
	}

	if size <= 0 {
		size = resp.ContentLength
	}
	if resp.ContentLength > size {
		httpx.Drain(resp.Body)
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("open shared file: %w", agentapi.ErrTooLarge)
	}

	return agentapi.LimitBody(agentapi.IdleBody(resp.Body, cancel, c.idle), size), nil
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", httpx.StripURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return httpx.StripURL(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return agentapi.DecodeError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", httpx.StripURL(err))
	}
	return nil
}
