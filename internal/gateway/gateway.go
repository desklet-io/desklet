package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

//go:generate go tool moq -skip-ensure -out mocks/token_source.go -pkg mocks . TokenSource

const (
	RunHeader     = "X-Desklet-Run"
	SessionHeader = "X-Desklet-Host-Session"
	maxBody       = 16 << 20
	mcpPrefix     = "/mcp/"
	secretBytes   = 32

	maxRunCalls    = 8
	maxModelCalls  = 16
	runRate        = 10
	runBurst       = 20
	maxLimiterWait = 2 * time.Second

	BridgePort = 3129
)

var (
	requestHeaders  = []string{"Content-Type", "Accept", "Mcp-Protocol-Version", "Mcp-Session-Id"}
	responseHeaders = []string{"Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Retry-After"}
)

type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Refresh(ctx context.Context, rejected string) (string, error)
}

type Opts struct {
	Endpoint string
	HTTP     *http.Client
	Tokens   TokenSource
	Limiter  *rate.Limiter
	Log      *slog.Logger
	Session  string
}

type Gateway struct {
	endpoint string
	http     *http.Client
	tokens   TokenSource
	limiter  *rate.Limiter
	log      *slog.Logger
	session  string

	modelHTTP *http.Client

	mu   sync.Mutex
	ctx  context.Context
	runs map[string]*runEntry
}

type runEntry struct {
	mcp       [sha256.Size]byte
	model     *Model
	modelHash [sha256.Size]byte
	srv       *served
	calls     runCalls

	mcpSlots      chan struct{}
	modelSlots    chan struct{}
	limit         *rate.Limiter
	usageReset    time.Time
	noCredits     bool
	notIncluded   bool
	signInRefused bool
}

type URLs struct {
	MCP   string
	Model string
	Port  int
}

var (
	errHomeInUse = errors.New("the program home is in use by another run")
	errBusy      = errors.New("desklet is busy")
)

func New(opts Opts) *Gateway {
	g := &Gateway{
		endpoint: opts.Endpoint,
		http:     opts.HTTP,
		tokens:   opts.Tokens,
		limiter:  opts.Limiter,
		log:      opts.Log,
		session:  opts.Session,
		runs:     map[string]*runEntry{},
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if g.http == nil {
		g.http = &http.Client{CheckRedirect: noRedirect}
	}
	// model calls stream for minutes and must keep the agent's own User-Agent and stay out of --debug logs
	g.modelHTTP = &http.Client{CheckRedirect: noRedirect}

	if g.limiter == nil {
		g.limiter = rate.NewLimiter(rate.Inf, 1)
	}
	if g.log == nil {
		g.log = slog.New(slog.DiscardHandler)
	}
	return g
}

func (g *Gateway) Start(ctx context.Context) {
	g.mu.Lock()
	g.ctx = ctx
	g.mu.Unlock()

	go func() {
		<-ctx.Done()
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, e := range g.runs {
			e.close()
		}
	}()
}

type served struct {
	srv *http.Server
	ln  net.Listener
}

func (s *served) close() {
	_ = s.srv.Close()
	_ = s.ln.Close()
}

func (g *Gateway) serveOn(ctx context.Context, ln net.Listener, h http.Handler) *served {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.log.ErrorContext(ctx, "gateway stopped", "err", err)
		}
	}()
	return &served{srv: srv, ln: ln}
}

func (g *Gateway) Add(run string, model *Model) (URLs, error) {
	return g.add(run, model, func(ctx context.Context) (net.Listener, int, error) {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return nil, 0, fmt.Errorf("listen on loopback: %w", err)
		}
		return ln, ln.Addr().(*net.TCPAddr).Port, nil
	})
}

// AddUnix serves the run only on a socket; inside the run's network namespace a bridge listens on BridgePort.
func (g *Gateway) AddUnix(run, path string, model *Model) (URLs, error) {
	return g.add(run, model, func(ctx context.Context) (net.Listener, int, error) {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
		if err != nil {
			return nil, 0, fmt.Errorf("listen on %s: %w", path, err)
		}
		return ln, BridgePort, nil
	})
}

func (g *Gateway) add(run string, model *Model, listen func(context.Context) (net.Listener, int, error)) (URLs, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx == nil {
		return URLs{}, errors.New("the gateway is not started")
	}
	if err := g.ctx.Err(); err != nil {
		return URLs{}, fmt.Errorf("add run %s: %w", run, err)
	}

	var calls runCalls
	if old := g.runs[run]; old != nil {
		calls = old.calls
		old.close()
		delete(g.runs, run)
	}
	if model != nil && model.Home != "" {
		for _, e := range g.runs {
			if e.model != nil && e.model.Home == model.Home {
				return URLs{}, fmt.Errorf("add run %s: %w", run, errHomeInUse)
			}
		}
	}

	ln, port, err := listen(g.ctx)
	if err != nil {
		return URLs{}, err
	}
	host := "127.0.0.1:" + strconv.Itoa(port)

	secret := newSecret()
	e := &runEntry{
		calls:      calls,
		mcp:        hashSecret(secret),
		mcpSlots:   make(chan struct{}, maxRunCalls),
		modelSlots: make(chan struct{}, maxModelCalls),
		limit:      rate.NewLimiter(runRate, runBurst),
	}
	urls := URLs{MCP: "http://" + host + mcpPrefix + secret, Port: port}
	if model != nil {
		modelSecret := newSecret()
		e.model = model
		e.modelHash = hashSecret(modelSecret)
		urls.Model = "http://" + host + modelPrefix + modelSecret
	}
	e.srv = g.serveOn(g.ctx, ln, &runHandler{g: g, run: run, host: host})
	g.runs[run] = e
	return urls, nil
}

func newSecret() string {
	b := make([]byte, secretBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (g *Gateway) Remove(run string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.runs[run]; e != nil {
		e.close()
		delete(g.runs, run)
	}
}

// Limited is the reset time of a 429 that is the run's latest model answer
func (g *Gateway) Limited(run string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.runs[run]; e != nil && !e.usageReset.IsZero() {
		return e.usageReset, true
	}
	return time.Time{}, false
}

func (g *Gateway) NoCredits(run string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.runs[run]
	return e != nil && e.noCredits
}

func (g *Gateway) NotIncluded(run string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.runs[run]
	return e != nil && e.notIncluded
}

func (g *Gateway) SignInRefused(run string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.runs[run]
	return e != nil && e.signInRefused
}

type modelAnswer struct {
	status        int
	header        http.Header
	noCredits     bool
	notIncluded   bool
	signInRefused bool
}

func (g *Gateway) noteAnswer(run string, a modelAnswer) {
	var reset time.Time
	if a.status == http.StatusTooManyRequests && !a.noCredits && !a.notIncluded {
		reset = limitReset(a.header, time.Now())
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.runs[run]; e != nil {
		e.usageReset, e.noCredits = reset, a.noCredits
		e.notIncluded, e.signInRefused = a.notIncluded, a.signInRefused
	}
}

func (e *runEntry) close() {
	e.srv.close()
}

func hashSecret(secret string) [sha256.Size]byte {
	return sha256.Sum256([]byte(secret))
}

type runHandler struct {
	g    *Gateway
	run  string
	host string
}

func (h *runHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	class := h.serve(sw, r)
	h.g.log.DebugContext(r.Context(), "gateway", "method", r.Method, "path", class, "status", sw.status,
		"duration", time.Since(start))
}

func (h *runHandler) serve(w http.ResponseWriter, r *http.Request) string {
	// a browser page can reach loopback; only local agents without an Origin may call
	if r.Header.Get("Origin") != "" || r.Host != h.host {
		http.Error(w, "forbidden", http.StatusForbidden)
		return "forbidden"
	}

	if rest, ok := strings.CutPrefix(r.URL.Path, modelPrefix); ok {
		return h.serveModel(w, r, rest)
	}
	h.serveMCP(w, r)
	return "mcp"
}

func (h *runHandler) serveMCP(w http.ResponseWriter, r *http.Request) {
	secret, ok := strings.CutPrefix(r.URL.Path, mcpPrefix)
	if !ok || secret == "" || strings.Contains(secret, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	h.g.mu.Lock()
	e := h.g.runs[h.run]
	ok = e != nil && e.mcp == hashSecret(secret)
	h.g.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}

	if !takeSlot(w, e.mcpSlots) {
		return
	}
	defer func() { <-e.mcpSlots }()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read request", http.StatusBadRequest)
		return
	}

	if h.g.admit(w, r, h.run, body) {
		h.g.forward(w, r, h.run, e.limit, body)
	}
}

// the slot is taken before the body is read, so a flood holds neither memory nor limiter reservations
func takeSlot(w http.ResponseWriter, slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		// net/http would otherwise wait to drain the unread body before answering
		w.Header().Set("Connection", "close")
		writeBusy(w)
		return false
	}
}

func writeBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	http.Error(w, "desklet is busy, retry shortly", http.StatusTooManyRequests)
}

func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, run string, limit *rate.Limiter, body []byte) {
	ctx := r.Context()

	token, err := g.tokens.Token(ctx)
	if err != nil {
		http.Error(w, "Desklet is unavailable", http.StatusServiceUnavailable)
		return
	}

	resp, err := g.send(ctx, r, run, limit, body, token)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		if token, err = g.tokens.Refresh(ctx, token); err != nil {
			http.Error(w, "Desklet is unavailable", http.StatusServiceUnavailable)
			return
		}
		resp, err = g.send(ctx, r, run, limit, body, token)
	}
	if errors.Is(err, errBusy) {
		writeBusy(w)
		return
	}
	if err != nil {
		http.Error(w, "Desklet is unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		http.Error(w, "Desklet is unavailable", http.StatusServiceUnavailable)
		return
	}

	for _, k := range responseHeaders {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	copyFlushing(w, resp.Body)
}

func (g *Gateway) send(ctx context.Context, in *http.Request, run string, limit *rate.Limiter, body []byte,
	token string) (*http.Response, error) {
	if err := waitBoth(ctx, limit, g.limiter); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for _, k := range requestHeaders {
		if v := in.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(RunHeader, run)
	req.Header.Set(SessionHeader, g.session)
	return g.http.Do(req)
}

func waitBoth(ctx context.Context, run, host *rate.Limiter) error {
	wctx, cancel := context.WithTimeout(ctx, maxLimiterWait)
	defer cancel()

	err := run.Wait(wctx)
	if err == nil {
		err = host.Wait(wctx)
	}
	if err != nil && ctx.Err() == nil {
		return errBusy
	}
	return err
}

func copyFlushing(w http.ResponseWriter, src io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
