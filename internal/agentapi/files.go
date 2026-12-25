package agentapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/httpx"
)

const (
	maxPutAttempts   = 5
	maxPutBackoff    = 16 * time.Second
	putJitter        = 0.2
	completeRetryFor = 150 * time.Second
)

type UploadReq struct {
	DeskID    string `json:"deskId,omitempty"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	MIME      string `json:"mime,omitempty"`
	VersionOf string `json:"versionOf,omitempty"`
	Summary   string `json:"summary,omitempty"`
	InReplyTo string `json:"inReplyTo,omitempty"`
}

var ErrTooLarge = errors.New("the file is larger than its declared size")

type uploadPart struct {
	label   string
	number  int
	url     string
	headers map[string]string
	offset  int64
	size    int64
}

type completedPart struct {
	Number int    `json:"number"`
	ETag   string `json:"etag"`
}

type completeReq struct {
	Parts []completedPart `json:"parts,omitempty"`
}

func (c *Client) Upload(ctx context.Context, req UploadReq, r io.ReaderAt) (Item, error) {
	var up UploadResponse
	if err := c.do(ctx, http.MethodPost, "/uploads", nil, req, &up); err != nil {
		return Item{}, fmt.Errorf("create upload: %w", err)
	}
	parts, err := uploadParts(up, req.Size)
	if err != nil {
		return Item{}, err
	}
	body, err := c.putParts(ctx, parts, r)
	if err != nil {
		return Item{}, err
	}
	item, err := c.completeUpload(ctx, up.ID, body)
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == CodeUploadIncomplete {
		if body, err = c.putParts(ctx, parts, r); err != nil {
			return Item{}, err
		}
		item, err = c.completeUpload(ctx, up.ID, body)
	}
	if errors.As(err, &ae) && ae.Code == CodeUploadFailed {
		return Item{}, fmt.Errorf("upload failed, put the file again: %w", err)
	}
	return item, err
}

func uploadParts(up UploadResponse, size int64) ([]uploadPart, error) {
	switch {
	case up.Put != nil:
		return []uploadPart{{label: "put file", url: up.Put.URL, headers: up.Put.Headers, size: size}}, nil
	case up.Multipart != nil:
		parts := make([]uploadPart, 0, len(up.Multipart.Parts))
		for _, p := range up.Multipart.Parts {
			parts = append(parts, uploadPart{
				label:  fmt.Sprintf("put part %d", p.Number),
				number: p.Number,
				url:    p.URL,
				offset: int64(p.Number-1) * up.Multipart.PartSize,
				size:   p.Size,
			})
		}
		return parts, nil
	}
	return nil, errors.New("create upload: no upload urls in the response")
}

func (c *Client) putParts(ctx context.Context, parts []uploadPart, r io.ReaderAt) (completeReq, error) {
	var out completeReq
	for _, p := range parts {
		etag, err := c.putWithRetry(ctx, p, r)
		if err != nil {
			return completeReq{}, err
		}
		if p.number == 0 {
			continue
		}
		if etag == "" {
			return completeReq{}, fmt.Errorf("%s: no ETag in the storage response", p.label)
		}
		out.Parts = append(out.Parts, completedPart{Number: p.number, ETag: etag})
	}
	return out, nil
}

func (c *Client) putWithRetry(ctx context.Context, p uploadPart, r io.ReaderAt) (string, error) {
	for attempt := 1; ; attempt++ {
		etag, retry, err := c.put(ctx, p, r)
		if err == nil {
			return etag, nil
		}
		if !retry || attempt >= maxPutAttempts || ctx.Err() != nil {
			return "", fmt.Errorf("%s: %w", p.label, err)
		}
		if serr := c.sleep(ctx, putBackoff(attempt-1)); serr != nil {
			return "", serr
		}
	}
}

func (c *Client) put(ctx context.Context, p uploadPart, r io.ReaderAt) (etag string, retry bool, err error) {
	if u, perr := url.Parse(p.url); perr != nil || !SecureURL(u) {
		return "", false, errors.New("put file: the storage link is not https")
	}

	var body io.Reader = http.NoBody
	if p.size > 0 {
		body = io.NewSectionReader(r, p.offset, p.size)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, p.url, body)
	if err != nil {
		return "", false, fmt.Errorf("build request: %w", httpx.StripURL(err))
	}
	req.ContentLength = p.size
	for k, v := range p.headers {
		if !strings.EqualFold(k, "Content-Length") {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", true, httpx.StripURL(err)
	}
	defer resp.Body.Close()
	httpx.Drain(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		retry = resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode >= 500
		return "", retry, fmt.Errorf("storage status %d", resp.StatusCode)
	}
	return resp.Header.Get("ETag"), false, nil
}

func putBackoff(retry int) time.Duration {
	d := float64(min(time.Second<<retry, maxPutBackoff))
	return time.Duration(d * (1 - putJitter + 2*putJitter*rand.Float64())) //nolint:gosec // jitter, not a secret
}

func (c *Client) completeUpload(ctx context.Context, id string, body completeReq) (Item, error) {
	var out Item
	opts := callOpts{key: newIdempotencyKey(), retryFor: completeRetryFor}
	path := "/uploads/" + url.PathEscape(id) + "/complete"
	if err := c.call(ctx, http.MethodPost, path, nil, body, &out, opts); err != nil {
		return Item{}, fmt.Errorf("complete upload: %w", err)
	}
	return out, nil
}

type redirect struct{ location *url.URL }

func (d *redirect) read(resp *http.Response) error {
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		httpx.Drain(resp.Body)
		return fmt.Errorf("expected a redirect, got status %d", resp.StatusCode)
	case resp.StatusCode < 300 || resp.StatusCode > 399:
		return DecodeError(resp)
	}
	loc, err := resp.Location()
	if err != nil {
		return fmt.Errorf("redirect status %d without a location", resp.StatusCode)
	}
	d.location = loc
	return nil
}

func (c *Client) Download(ctx context.Context, id string, size int64) (io.ReadCloser, error) {
	var rd redirect
	q := url.Values{"variant": {"blob"}}
	if err := c.do(ctx, http.MethodGet, "/items/"+url.PathEscape(id)+"/download", q, nil, &rd); err != nil {
		return nil, fmt.Errorf("download: %w", err)
	}
	if !SecureURL(rd.location) {
		return nil, errors.New("download: the storage link is not https")
	}

	dctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(dctx, http.MethodGet, rd.location.String(), http.NoBody)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("download: build request: %w", httpx.StripURL(err))
	}
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := c.http.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("download: %w", httpx.StripURL(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		httpx.Drain(resp.Body)
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("download: storage status %d", resp.StatusCode)
	}

	if size <= 0 {
		size = resp.ContentLength
	}
	if resp.ContentLength > size {
		httpx.Drain(resp.Body)
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("download: %w", ErrTooLarge)
	}

	return LimitBody(IdleBody(resp.Body, cancel, c.downloadIdle), size), nil
}

type limitBody struct {
	io.ReadCloser
	left int64
}

func LimitBody(body io.ReadCloser, size int64) io.ReadCloser {
	if size <= 0 {
		return body
	}
	return &limitBody{ReadCloser: body, left: size}
}

func (b *limitBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, ErrTooLarge
	}

	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.left {
		n, b.left = int(b.left), -1
		return n, ErrTooLarge
	}
	b.left -= int64(n)
	return n, err
}
