package runtimes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	chatGPTRefreshBefore  = 24 * time.Hour
	chatGPTRefreshTimeout = 30 * time.Second
	maxChatGPTRefreshBody = 1 << 20
	maxChatGPTModelsBody  = 4 << 20
)

var (
	ErrNoSignIn      = errors.New("not signed in with a ChatGPT plan")
	ErrSignInRefused = gateway.ErrSignInRefused

	errSignInBusy = errors.New("a sign-in is in progress")
)

const chatGPTNotIncluded = `"usage_not_included"`

type ChatGPT struct {
	Upstream string
	Path     string
	Routes   []gateway.Route
	TokenURL string
	ClientID string
}

type ChatGPTToken struct {
	AccessToken string
	AccountID   string
	Tier        string
}

type ChatGPTSourceOpts struct {
	Dir     *hoststate.Dir
	Runtime string
	ChatGPT *ChatGPT
	HTTP    *http.Client
	Now     func() time.Time
	Timeout time.Duration
}

type ChatGPTSource struct {
	opts    ChatGPTSourceOpts
	refresh chan struct{}
}

func NewChatGPTSource(opts ChatGPTSourceOpts) *ChatGPTSource {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout == 0 {
		opts.Timeout = chatGPTRefreshTimeout
	}
	return &ChatGPTSource{opts: opts, refresh: make(chan struct{}, 1)}
}

func (c ChatGPT) Vendor() gateway.Vendor {
	return gateway.Vendor{
		Upstream:    c.Upstream,
		KeyHeaders:  map[gateway.KeyKind]string{gateway.KeyChatGPT: "Authorization"},
		Routes:      c.Routes,
		NotIncluded: chatGPTNotIncluded,
	}
}

func (s *ChatGPTSource) Check() error {
	_, err := s.load()
	return err
}

func (s *ChatGPTSource) Identity() (tier, account string) {
	t, err := s.load()
	if err != nil {
		return "", ""
	}
	tok := chatGPTToken(t)
	return tok.Tier, tok.AccountID
}

func (s *ChatGPTSource) ChannelOffer(ctx context.Context, clientVersion string, o Offer) (Offer, error) {
	listed, err := s.listed(ctx, clientVersion)
	if err != nil {
		return Offer{}, err
	}
	return channelOffer(o, listed), nil
}

// codex-acp refuses models outside its presets and the channel refuses presets it does not serve
func channelOffer(o Offer, listed map[string][]string) Offer {
	out := Offer{Models: []Model{}, At: o.At}
	for _, m := range o.Models {
		if efforts, ok := listed[m.Value]; ok {
			out.Models = append(out.Models, Model{Value: m.Value, Name: m.Name, Efforts: keptChoices(m.Efforts, efforts)})
		}
	}

	if efforts, ok := listed[o.DefaultModel]; ok {
		out.DefaultModel = o.DefaultModel
		out.DefaultEfforts = keptChoices(o.DefaultEfforts, efforts)
	} else {
		out.DefaultEfforts = []Choice{}
	}
	return out
}

func keptChoices(list []Choice, values []string) []Choice {
	out := []Choice{}
	for _, c := range list {
		if slices.Contains(values, c.Value) {
			out = append(out, c)
		}
	}
	return out
}

type channelEffort string

func (e *channelEffort) UnmarshalJSON(data []byte) error {
	var preset struct {
		Effort string `json:"effort"`
	}
	if err := json.Unmarshal(data, &preset); err == nil {
		*e = channelEffort(preset.Effort)
		return nil
	}
	return json.Unmarshal(data, (*string)(e))
}

func (s *ChatGPTSource) listed(ctx context.Context, clientVersion string) (map[string][]string, error) {
	tok, err := s.Token(ctx)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	u := s.opts.ChatGPT.Upstream + s.opts.ChatGPT.Path + "/models?client_version=" + url.QueryEscape(clientVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build the models request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("ChatGPT-Account-Id", tok.AccountID)

	resp, err := s.opts.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read the plan's models: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read the plan's models: %s", resp.Status)
	}

	var got struct {
		Models []struct {
			Slug       string          `json:"slug"`
			Visibility string          `json:"visibility"`
			Levels     []channelEffort `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxChatGPTModelsBody)).Decode(&got); err != nil {
		return nil, fmt.Errorf("decode the plan's models: %w", err)
	}

	listed := map[string][]string{}
	for _, m := range got.Models {
		if m.Visibility != "list" {
			continue
		}
		efforts := []string{}
		for _, l := range m.Levels {
			efforts = append(efforts, string(l))
		}
		listed[m.Slug] = efforts
	}
	return listed, nil
}

func (s *ChatGPTSource) ModelKey(ctx context.Context, rejected string) (gateway.Key, error) {
	t, err := s.Refresh(ctx, rejected)
	if err != nil {
		return gateway.Key{}, err
	}
	return gateway.Key{Kind: gateway.KeyChatGPT, Value: t.AccessToken, Account: t.AccountID}, nil
}

func (s *ChatGPTSource) Token(ctx context.Context) (ChatGPTToken, error) {
	return s.Refresh(ctx, "")
}

func (s *ChatGPTSource) Refresh(ctx context.Context, rejected string) (ChatGPTToken, error) {
	t, err := s.load()
	if err != nil {
		return ChatGPTToken{}, err
	}
	if s.fresh(t, rejected) {
		return chatGPTToken(t), nil
	}

	select {
	case s.refresh <- struct{}{}:
	case <-ctx.Done():
		return ChatGPTToken{}, ctx.Err()
	}
	defer func() { <-s.refresh }()

	// the vendor rotates the refresh token, so a refresh the caller abandons must still save the new one
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.opts.Timeout)
	defer cancel()
	usable := s.valid(t, rejected, 0)
	next, err := s.refreshLocked(rctx, rejected, !usable)
	if err != nil && !errors.Is(err, ErrSignInRefused) && usable {
		return chatGPTToken(t), nil
	}
	return next, err
}

func (s *ChatGPTSource) refreshLocked(ctx context.Context, rejected string, wait bool) (ChatGPTToken, error) {
	unlock, err := s.lock(ctx, wait)
	if err != nil {
		return ChatGPTToken{}, err
	}
	defer unlock()

	used, err := s.load()
	if err != nil {
		return ChatGPTToken{}, err
	}
	if s.fresh(used, rejected) {
		return chatGPTToken(used), nil
	}

	next, err := s.exchange(ctx, used)
	if errors.Is(err, ErrSignInRefused) {
		// codex may have rotated the refresh token under its own lock while ours was out
		if current, lerr := s.load(); lerr == nil && current.RefreshToken != used.RefreshToken {
			return chatGPTToken(current), nil
		}
		return ChatGPTToken{}, errors.Join(err, s.markRefused(used.RefreshToken))
	}
	if err != nil {
		return ChatGPTToken{}, err
	}

	current, err := s.load()
	if err != nil {
		return ChatGPTToken{}, err
	}
	if current.RefreshToken != used.RefreshToken {
		return chatGPTToken(current), nil
	}
	if err := s.opts.Dir.SaveChatGPT(s.opts.Runtime, next, s.opts.Now()); err != nil {
		return ChatGPTToken{}, fmt.Errorf("save the refreshed sign-in: %w", err)
	}
	return chatGPTToken(next), nil
}

func (s *ChatGPTSource) load() (hoststate.ChatGPTTokens, error) {
	t, ok, err := s.opts.Dir.LoadChatGPT(s.opts.Runtime)
	if err != nil {
		return hoststate.ChatGPTTokens{}, err
	}
	if !ok {
		return hoststate.ChatGPTTokens{}, ErrNoSignIn
	}

	refused, err := s.opts.Dir.ChatGPTRefused(s.opts.Runtime, t.RefreshToken)
	if err != nil {
		return hoststate.ChatGPTTokens{}, err
	}
	if refused {
		return hoststate.ChatGPTTokens{}, ErrSignInRefused
	}
	return t, nil
}

// a login holding the lock must not stall model calls while the stored token still works
func (s *ChatGPTSource) lock(ctx context.Context, wait bool) (unlock func(), err error) {
	if wait {
		return s.opts.Dir.LockChatGPT(ctx, s.opts.Runtime)
	}

	unlock, ok, err := s.opts.Dir.TryLockChatGPT(s.opts.Runtime)
	if err == nil && !ok {
		err = errSignInBusy
	}
	return unlock, err
}

func (s *ChatGPTSource) markRefused(refreshToken string) error {
	if err := s.opts.Dir.MarkChatGPTRefused(s.opts.Runtime, refreshToken); err != nil {
		return fmt.Errorf("remember the refused sign-in: %w", err)
	}
	if err := s.opts.Dir.MarkRuntimesChanged(); err != nil {
		return fmt.Errorf("report the refused sign-in: %w", err)
	}
	return nil
}

func (s *ChatGPTSource) fresh(t hoststate.ChatGPTTokens, rejected string) bool {
	return s.valid(t, rejected, chatGPTRefreshBefore)
}

// a token whose expiry cannot be read is kept until the upstream answers 401
func (s *ChatGPTSource) valid(t hoststate.ChatGPTTokens, rejected string, margin time.Duration) bool {
	exp := chatGPTExpiry(t.AccessToken)
	return t.AccessToken != rejected && (exp.IsZero() || exp.After(s.opts.Now().Add(margin)))
}

func (s *ChatGPTSource) exchange(ctx context.Context, t hoststate.ChatGPTTokens) (hoststate.ChatGPTTokens, error) {
	body, err := json.Marshal(map[string]string{
		"client_id": s.opts.ChatGPT.ClientID, "grant_type": "refresh_token", "refresh_token": t.RefreshToken,
		"scope": "openid profile email",
	})
	if err != nil {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("encode the refresh: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.opts.ChatGPT.TokenURL, bytes.NewReader(body))
	if err != nil {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("build the refresh: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.opts.HTTP.Do(req)
	if err != nil {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("refresh the sign-in: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("%w: %s", ErrSignInRefused, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("refresh the sign-in: %s", resp.Status)
	}

	var got hoststate.ChatGPTTokens
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxChatGPTRefreshBody)).Decode(&got); err != nil {
		return hoststate.ChatGPTTokens{}, fmt.Errorf("read the refreshed sign-in: %w", err)
	}
	if got.AccessToken == "" {
		return hoststate.ChatGPTTokens{}, errors.New("the refreshed sign-in has no access token")
	}

	next := t
	next.AccessToken = got.AccessToken
	if got.RefreshToken != "" {
		next.RefreshToken = got.RefreshToken
	}
	if got.IDToken != "" {
		next.IDToken = got.IDToken
	}
	if id := chatGPTClaims(next.IDToken).AccountID; id != "" {
		next.AccountID = id
	}
	return next, nil
}

func chatGPTToken(t hoststate.ChatGPTTokens) ChatGPTToken {
	claims := chatGPTClaims(t.IDToken)
	account := claims.AccountID
	if account == "" {
		account = t.AccountID
	}
	return ChatGPTToken{AccessToken: t.AccessToken, AccountID: account, Tier: claims.Tier}
}

type chatGPTAuth struct {
	Tier      string `json:"chatgpt_plan_type"`
	AccountID string `json:"chatgpt_account_id"`
}

func chatGPTClaims(idToken string) chatGPTAuth {
	var claims struct {
		Auth chatGPTAuth `json:"https://api.openai.com/auth"`
	}
	_ = decodeJWT(idToken, &claims)
	return claims.Auth
}

func chatGPTExpiry(accessToken string) time.Time {
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if decodeJWT(accessToken, &claims) != nil || claims.Exp == 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

func decodeJWT(token string, v any) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("decode the JWT: %w", err)
	}
	return json.Unmarshal(payload, v)
}
