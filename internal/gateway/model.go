package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	modelPrefix  = "/model/"
	maxModelBody = 32 << 20
	maxErrorBody = 64 << 10
)

var (
	ErrNoCredits     = errors.New("the key's account has no credits left")
	ErrKeyRefused    = errors.New("refused the key")
	ErrSignInRefused = errors.New("the ChatGPT sign-in was refused")
)

type KeyKind string

const (
	KeyAPI     KeyKind = "api_key"
	KeyOAuth   KeyKind = "oauth_token"
	KeyChatGPT KeyKind = "chatgpt"
)

const chatGPTAccountHeader = "ChatGPT-Account-Id"

type Key struct {
	Kind    KeyKind
	Value   string
	Account string
}

// a "*" in Path matches within one segment: "/v1beta/models/*:countTokens"
type Route struct {
	Method string
	Path   string
}

type Vendor struct {
	Upstream   string
	KeyHeaders map[KeyKind]string
	Routes     []Route
	Models     ModelList
	Credits    Credits
	// a body marker of an answer that the program is not in the person's plan at all
	NotIncluded string
}

// the vendor validates a request before its balance, so only a real, tiny call shows an empty account
type Credits struct {
	Path  string
	Body  string
	Empty string
}

func (c Credits) noneLeft(status int, body []byte) bool {
	return c.Empty != "" && status == http.StatusTooManyRequests && bytes.Contains(body, []byte(c.Empty))
}

type ModelList struct {
	Path    string
	Headers map[KeyKind]map[string]string
}

type Model struct {
	Vendor Vendor
	// rejected is the value the vendor just refused, "" asks for the current one
	Key func(ctx context.Context, rejected string) (Key, error)
	// the program home the model URL is written into; two live runs never share one
	Home string
}

var (
	modelRequestHeaders = []string{
		"Content-Type", "Content-Encoding", "Accept", "User-Agent",
		"Anthropic-Version", "Anthropic-Beta", "X-App", "X-Claude-Code-Session-Id", "X-Stainless-*",
		"Originator", "Session-Id", "Thread-Id", "X-Client-Request-Id", "X-Codex-*",
	}
	modelResponseHeaders = []string{
		"Content-Type", "Retry-After", "Request-Id", "X-Request-Id", "Anthropic-Ratelimit-*", "X-Ratelimit-*",
		"X-Codex-*",
	}
)

func (h *runHandler) serveModel(w http.ResponseWriter, r *http.Request, rest string) string {
	secret, sub, _ := strings.Cut(rest, "/")
	sub = "/" + sub

	h.g.mu.Lock()
	var model *Model
	e := h.g.runs[h.run]
	if e != nil && e.model != nil && e.modelHash == hashSecret(secret) {
		model = e.model
	}
	h.g.mu.Unlock()
	if model == nil {
		http.NotFound(w, r)
		return "model"
	}

	route, ok := model.Vendor.match(r.Method, sub, r.URL.RawPath)
	if !ok {
		http.NotFound(w, r)
		return "model"
	}

	if !takeSlot(w, e.modelSlots) {
		return route
	}
	defer func() { <-e.modelSlots }()

	h.g.forwardModel(w, r, h.run, model, sub)
	return route
}

func (v Vendor) match(method, sub, rawPath string) (string, bool) {
	if rawPath != "" || path.Clean(sub) != sub {
		return "", false
	}
	for _, rt := range v.Routes {
		if rt.Method == method && matchPath(rt.Path, sub) {
			return rt.Path, true
		}
	}
	return "", false
}

func matchPath(pattern, p string) bool {
	before, after, wild := strings.Cut(pattern, "*")
	if !wild {
		return pattern == p
	}
	mid, ok := strings.CutPrefix(p, before)
	if !ok {
		return false
	}
	mid, ok = strings.CutSuffix(mid, after)
	return ok && mid != "" && !strings.Contains(mid, "/") && mid != "." && mid != ".."
}

func (g *Gateway) forwardModel(w http.ResponseWriter, r *http.Request, run string, model *Model, sub string) {
	ctx := r.Context()

	key, err := model.Key(ctx, "")
	if errors.Is(err, ErrSignInRefused) {
		g.noteAnswer(run, modelAnswer{status: http.StatusUnauthorized, signInRefused: true})
		http.Error(w, "the ChatGPT sign-in on this computer was refused", http.StatusUnauthorized)
		return
	}
	if err != nil {
		http.Error(w, "the model key could not be read on this computer", http.StatusServiceUnavailable)
		return
	}
	header := model.Vendor.KeyHeaders[key.Kind]
	if key.Value == "" || header == "" {
		http.Error(w, "no model key is stored on this computer", http.StatusServiceUnavailable)
		return
	}

	target, err := url.Parse(model.Vendor.Upstream)
	if err != nil {
		http.Error(w, "the model upstream is invalid", http.StatusBadGateway)
		return
	}
	target.Path = strings.TrimSuffix(target.Path, "/") + sub
	target.RawQuery = r.URL.RawQuery

	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), http.MaxBytesReader(w, r.Body, maxModelBody))
	if err != nil {
		http.Error(w, "the request to the model could not be built", http.StatusBadGateway)
		return
	}
	req.ContentLength = r.ContentLength
	copyHeaders(req.Header, r.Header, modelRequestHeaders)
	setKey(req.Header, header, key.Value)
	if key.Kind == KeyChatGPT && key.Account != "" {
		req.Header.Set(chatGPTAccountHeader, key.Account)
	}

	resp, err := g.modelHTTP.Do(req) //nolint:gosec // the host is the runtime spec's vendor, the path an allowlisted route
	if err != nil {
		if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "the model is unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	answer := modelAnswer{status: resp.StatusCode, header: resp.Header}
	body := io.Reader(resp.Body)
	if model.Vendor.readsError(resp.StatusCode) {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		answer.noCredits = model.Vendor.Credits.noneLeft(resp.StatusCode, b)
		answer.notIncluded = model.Vendor.NotIncluded != "" && bytes.Contains(b, []byte(model.Vendor.NotIncluded))
		body = io.MultiReader(bytes.NewReader(b), resp.Body)
	}

	// the request body is spent, so the runtime retries the call with the refreshed token
	if resp.StatusCode == http.StatusUnauthorized && key.Kind == KeyChatGPT {
		_, err := model.Key(ctx, key.Value)
		answer.signInRefused = errors.Is(err, ErrSignInRefused)
	}

	g.noteAnswer(run, answer)
	copyHeaders(w.Header(), resp.Header, modelResponseHeaders)
	w.WriteHeader(resp.StatusCode)
	copyFlushing(w, body)
}

func (v Vendor) readsError(status int) bool {
	if v.NotIncluded != "" && status >= http.StatusBadRequest {
		return true
	}
	return v.Credits.Empty != "" && status == http.StatusTooManyRequests
}

func limitReset(h http.Header, now time.Time) time.Time {
	var reset time.Time
	later := func(t time.Time) {
		if t.After(reset) {
			reset = t
		}
	}

	if sec, err := strconv.ParseInt(h.Get("Anthropic-Ratelimit-Unified-Reset"), 10, 64); err == nil {
		later(time.Unix(sec, 0))
	}
	// a window the channel reports as not spent is not the limit that refused the call
	for _, w := range []string{"X-Codex-Primary-", "X-Codex-Secondary-"} {
		if used, err := strconv.ParseFloat(h.Get(w+"Used-Percent"), 64); err == nil && used < 100 {
			continue
		}
		if sec, err := strconv.ParseFloat(h.Get(w+"Reset-After-Seconds"), 64); err == nil {
			later(now.Add(time.Duration(sec * float64(time.Second))))
		}
	}
	for _, k := range []string{"X-Ratelimit-Reset-Requests", "X-Ratelimit-Reset-Tokens"} {
		if d, err := time.ParseDuration(h.Get(k)); err == nil {
			later(now.Add(d))
		}
	}
	if !reset.IsZero() {
		return reset.UTC()
	}

	ra := h.Get("Retry-After")
	if sec, err := strconv.Atoi(ra); err == nil {
		return now.Add(time.Duration(sec) * time.Second).UTC()
	}
	if t, err := http.ParseTime(ra); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func (v Vendor) CheckKey(ctx context.Context, hc *http.Client, key Key) error {
	header := v.KeyHeaders[key.Kind]
	if header == "" || v.Models.Path == "" {
		return fmt.Errorf("the key kind %s cannot be checked", key.Kind)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(v.Upstream, "/")+v.Models.Path,
		http.NoBody)
	if err != nil {
		return fmt.Errorf("build the test call: %w", err)
	}
	for k, val := range v.Models.Headers[key.Kind] {
		req.Header.Set(k, val)
	}
	setKey(req.Header, header, key.Value)

	client := *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))

	switch {
	case resp.StatusCode/100 == 2:
		return v.checkCredits(ctx, &client, header, key)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s %w (%d)", req.URL.Host, ErrKeyRefused, resp.StatusCode)
	}
	return fmt.Errorf("%s answered %d to the test call", req.URL.Host, resp.StatusCode)
}

func (v Vendor) checkCredits(ctx context.Context, client *http.Client, header string, key Key) error {
	if v.Credits.Path == "" {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(v.Upstream, "/")+v.Credits.Path,
		strings.NewReader(v.Credits.Body))
	if err != nil {
		return fmt.Errorf("build the credit check: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	setKey(req.Header, header, key.Value)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if v.Credits.noneLeft(resp.StatusCode, body) {
		return ErrNoCredits
	}
	return nil
}

func setKey(h http.Header, header, value string) {
	if strings.EqualFold(header, "Authorization") {
		h.Set(header, "Bearer "+value)
		return
	}
	h.Set(header, value)
}

func copyHeaders(dst, src http.Header, allow []string) {
	for k, vs := range src {
		if allowedHeader(k, allow) {
			dst[k] = append([]string(nil), vs...)
		}
	}
}

func allowedHeader(name string, allow []string) bool {
	for _, a := range allow {
		if prefix, ok := strings.CutSuffix(a, "*"); ok {
			if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
				return true
			}
		} else if strings.EqualFold(name, a) {
			return true
		}
	}
	return false
}
