package netproxy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	dialTimeout     = 30 * time.Second
	maxDeniedEvents = 20
	maxTunnels      = 256
	idleTimeout     = 10 * time.Minute
	helloTimeout    = 10 * time.Second

	BridgePort = 3128

	proxyUser = "desklet"
)

type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type Dialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

type Opts struct {
	Allow      Rule
	Upstream   func() *url.URL
	Resolver   Resolver
	Dialer     Dialer
	AddrFilter func(netip.Addr) bool
	OnDenied   func(host string)
	Log        *slog.Logger
	AllowLevel slog.Level
	MaxTunnels int
	Idle       time.Duration
	Secret     string
}

type Proxy struct {
	allow      Rule
	upstream   func() *url.URL
	resolver   Resolver
	dialer     Dialer
	filter     func(netip.Addr) bool
	onDenied   func(string)
	log        *slog.Logger
	allowLevel slog.Level
	maxTunnels int
	idle       time.Duration
	auth       string
	reverse    *httputil.ReverseProxy
	transport  *http.Transport

	mu      sync.Mutex
	denied  map[string]bool
	servers []*http.Server
	tunnels map[net.Conn]struct{}
	open    int
	closed  bool
	done    chan struct{}
}

type targetKey struct{}

func New(opts Opts) *Proxy {
	p := &Proxy{
		allow:      opts.Allow,
		upstream:   opts.Upstream,
		resolver:   opts.Resolver,
		dialer:     opts.Dialer,
		filter:     opts.AddrFilter,
		onDenied:   opts.OnDenied,
		log:        opts.Log,
		allowLevel: opts.AllowLevel,
		maxTunnels: cmp.Or(opts.MaxTunnels, maxTunnels),
		idle:       cmp.Or(opts.Idle, idleTimeout),
		denied:     map[string]bool{},
		tunnels:    map[net.Conn]struct{}{},
		done:       make(chan struct{}),
	}
	if opts.Secret != "" {
		p.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+opts.Secret))
	}
	if p.upstream == nil {
		p.upstream = func() *url.URL { return nil }
	}
	if p.resolver == nil {
		p.resolver = net.DefaultResolver
	}
	if p.dialer == nil {
		p.dialer = &net.Dialer{Timeout: dialTimeout}
	}
	if p.filter == nil {
		p.filter = PublicAddr
	}
	if p.onDenied == nil {
		p.onDenied = func(string) {}
	}
	if p.log == nil {
		p.log = slog.New(slog.DiscardHandler)
	}

	p.transport = &http.Transport{
		Proxy:               func(*http.Request) (*url.URL, error) { return p.upstream(), nil },
		DialContext:         p.dialer.DialContext,
		TLSHandshakeTimeout: dialTimeout,
		IdleConnTimeout:     90 * time.Second,
	}
	p.reverse = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Host = pr.In.Context().Value(targetKey{}).(string)
			pr.Out.Host = pr.In.Host
		},
		Transport:     p.transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "the destination is unreachable", http.StatusBadGateway)
		},
	}
	return p
}

func (p *Proxy) Serve(ctx context.Context, dir string, unix bool) (port int, socket string, err error) {
	if unix {
		socket = filepath.Join(dir, "proxy.sock")
		if err := p.ServeUnix(ctx, socket); err != nil {
			return 0, "", err
		}
		return BridgePort, socket, nil
	}

	port, err = p.ServeTCP(ctx, "127.0.0.1:0")
	return port, "", err
}

func (p *Proxy) ServeTCP(ctx context.Context, addr string) (int, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return 0, fmt.Errorf("listen for proxy clients: %w", err)
	}
	if err := p.serve(ctx, ln); err != nil {
		return 0, err
	}
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (p *Proxy) ServeUnix(ctx context.Context, path string) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("listen for proxy clients: %w", err)
	}
	return p.serve(ctx, ln)
}

func (p *Proxy) Close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.done)
	}
	servers, tunnels := p.servers, p.tunnels
	p.servers, p.tunnels = nil, map[net.Conn]struct{}{}
	p.mu.Unlock()

	for _, s := range servers {
		_ = s.Close()
	}
	for c := range tunnels {
		_ = c.Close()
	}
	p.transport.CloseIdleConnections()
}

func (p *Proxy) serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       p.idle,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = ln.Close()
		return errors.New("proxy closed")
	}
	p.servers = append(p.servers, srv)
	p.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			p.Close()
		case <-p.done:
		}
	}()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.log.ErrorContext(ctx, "proxy stopped", "err", err)
		}
	}()
	return nil
}

func URL(port int, secret string) string {
	return (&url.URL{Scheme: "http", User: url.UserPassword(proxyUser, secret),
		Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}).String()
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="desklet"`)
		http.Error(w, "this proxy serves only its own run", http.StatusProxyAuthRequired)
		return
	}

	switch {
	case r.Method == http.MethodConnect:
		p.connect(w, r)
	case r.URL.IsAbs() && r.URL.Scheme == "http":
		p.forward(w, r)
	default:
		http.Error(w, "only proxy requests are served here", http.StatusBadRequest)
	}
}

func (p *Proxy) authorized(r *http.Request) bool {
	if p.auth == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(p.auth)) == 1
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, ok := splitHostPort(r.Host, 0)
	if !ok {
		http.Error(w, "bad CONNECT target", http.StatusBadRequest)
		return
	}

	addrs, ok := p.check(w, r, host, port)
	if !ok {
		return
	}

	if !p.reserve() {
		p.log.WarnContext(r.Context(), "too many open connections", "host", host, "limit", p.maxTunnels)
		http.Error(w, "too many open connections", http.StatusServiceUnavailable)
		return
	}
	defer p.release()

	conn, err := p.dialTarget(r.Context(), addrs, port)
	if err != nil {
		http.Error(w, "the destination is unreachable", http.StatusBadGateway)
		return
	}

	client, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = conn.Close()
		return
	}
	if _, err := rw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n"); err != nil || rw.Flush() != nil {
		_ = conn.Close()
		_ = client.Close()
		return
	}

	p.tunnel(r.Context(), client, rw.Reader, conn, host, port)
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	host, port, ok := splitHostPort(r.URL.Host, 80)
	if !ok {
		http.Error(w, "bad request target", http.StatusBadRequest)
		return
	}

	addrs, ok := p.check(w, r, host, port)
	if !ok {
		return
	}

	if !p.reserve() {
		p.log.WarnContext(r.Context(), "too many open connections", "host", host, "limit", p.maxTunnels)
		http.Error(w, "too many open connections", http.StatusServiceUnavailable)
		return
	}
	defer p.release()

	target := netip.AddrPortFrom(addrs[0], uint16(port)).String()
	p.reverse.ServeHTTP(&trackWriter{ResponseWriter: w, p: p}, r.WithContext(context.WithValue(r.Context(), targetKey{}, target)))
}

type trackWriter struct {
	http.ResponseWriter
	p *Proxy
}

func (w *trackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *trackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("hijack: %w", err)
	}

	w.p.mu.Lock()
	defer w.p.mu.Unlock()
	if w.p.closed {
		_ = conn.Close()
		return nil, nil, errors.New("proxy closed")
	}
	w.p.tunnels[conn] = struct{}{}
	return &trackedConn{Conn: conn, p: w.p}, rw, nil
}

type trackedConn struct {
	net.Conn
	p    *Proxy
	once sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.p.mu.Lock()
		delete(c.p.tunnels, c.Conn)
		c.p.mu.Unlock()
	})
	return c.Conn.Close()
}

func (p *Proxy) check(w http.ResponseWriter, r *http.Request, host string, port int) ([]netip.Addr, bool) {
	ctx := r.Context()

	if !p.allow.AllowsHost(host) || !p.allow.AllowsPort(port) {
		p.deny(ctx, w, host, port, "not allowed by this computer's network rule")
		return nil, false
	}

	addrs, err := p.resolve(ctx, host)
	if err != nil {
		p.log.InfoContext(ctx, "deny", "host", host, "port", port, "reason", "unresolved")
		http.Error(w, "the destination name does not resolve", http.StatusBadGateway)
		return nil, false
	}
	for _, a := range addrs {
		if !p.filter(a) {
			p.deny(ctx, w, host, port, "a local or private address")
			return nil, false
		}
	}

	p.log.Log(ctx, p.allowLevel, "allow", "host", host, "port", port)
	return addrs, true
}

func (p *Proxy) deny(ctx context.Context, w http.ResponseWriter, host string, port int, reason string) {
	p.refuse(ctx, host, port, reason)
	http.Error(w, "blocked a connection to "+host+": "+reason, http.StatusForbidden)
}

func (p *Proxy) refuse(ctx context.Context, host string, port int, reason string) {
	p.log.InfoContext(ctx, "deny", "host", host, "port", port, "reason", reason)

	p.mu.Lock()
	first := !p.denied[host] && len(p.denied) < maxDeniedEvents
	if first {
		p.denied[host] = true
	}
	p.mu.Unlock()
	if first {
		p.onDenied(host)
	}
}

func (p *Proxy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}

	addrs, err := p.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("no addresses")
	}
	return addrs, nil
}

func (p *Proxy) dialTarget(ctx context.Context, addrs []netip.Addr, port int) (net.Conn, error) {
	up := p.upstream()

	var err error
	for _, a := range addrs {
		target := netip.AddrPortFrom(a, uint16(port)).String()

		var conn net.Conn
		if up == nil {
			conn, err = p.dialer.DialContext(ctx, "tcp", target)
		} else {
			conn, err = p.dialUpstream(ctx, up, target)
		}
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func (p *Proxy) dialUpstream(ctx context.Context, up *url.URL, target string) (net.Conn, error) {
	if up.Scheme != "http" {
		return nil, fmt.Errorf("upstream proxy scheme %q is not supported", up.Scheme)
	}

	addr := up.Host
	if up.Port() == "" {
		addr = net.JoinHostPort(up.Hostname(), "80")
	}
	conn, err := p.dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: target},
		Host:   target,
		Header: http.Header{},
	}
	if u := up.User; u != nil {
		pass, _ := u.Password()
		req.Header.Set("Proxy-Authorization",
			"Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pass)))
	}

	_ = conn.SetDeadline(time.Now().Add(dialTimeout))
	br := bufio.NewReader(conn)
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("upstream proxy: %s", resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})

	return &bufferedConn{Conn: conn, r: br}, nil
}

func (p *Proxy) tunnel(ctx context.Context, client net.Conn, clientR io.Reader, target net.Conn, host string, port int) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = client.Close()
		_ = target.Close()
		return
	}
	p.tunnels[client] = struct{}{}
	p.tunnels[target] = struct{}{}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.tunnels, client)
		delete(p.tunnels, target)
		p.mu.Unlock()
		_ = client.Close()
		_ = target.Close()
	}()

	if !p.allow.Any {
		hello, ok := p.hello(ctx, client, clientR, host, port)
		if !ok {
			return
		}
		clientR = io.MultiReader(bytes.NewReader(hello), clientR)
	}

	touch := func() {
		at := time.Now().Add(p.idle)
		_ = client.SetDeadline(at)
		_ = target.SetDeadline(at)
	}
	touch()

	done := make(chan struct{}, 2)
	pipe := func(dst net.Conn, src io.Reader) {
		_, _ = io.Copy(dst, activeReader{r: src, touch: touch})
		if c, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(target, clientR)
	go pipe(client, target)
	<-done
	<-done
}

// a CDN routes by the TLS server name, so a tunnel opened for an allowed name must not name another site
func (p *Proxy) hello(ctx context.Context, client net.Conn, clientR io.Reader, host string, port int) ([]byte, bool) {
	_ = client.SetReadDeadline(time.Now().Add(min(helloTimeout, p.idle)))
	raw, name, err := readClientHello(clientR)

	var refused refusal
	switch {
	case errors.As(err, &refused):
		p.refuse(ctx, host, port, string(refused))
		return nil, false
	case err != nil:
		p.log.DebugContext(ctx, "tunnel closed before a TLS hello", "host", host, "port", port)
		return nil, false
	case name != host:
		blocked := host
		if validName(name) {
			blocked = name
		}
		p.refuse(ctx, blocked, port, "a TLS server name other than the CONNECT name "+host)
		return nil, false
	}
	return raw, true
}

func (p *Proxy) reserve() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open >= p.maxTunnels {
		return false
	}
	p.open++
	return true
}

func (p *Proxy) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open--
}

// a tunnel is idle only when neither direction moves, so a long download never times out its quiet upload side
type activeReader struct {
	r     io.Reader
	touch func()
}

func (a activeReader) Read(b []byte) (int, error) {
	n, err := a.r.Read(b)
	if n > 0 {
		a.touch()
	}
	return n, err
}

func splitHostPort(hostport string, defaultPort int) (host string, port int, ok bool) {
	host, portS, err := net.SplitHostPort(hostport)
	if err != nil {
		if defaultPort == 0 {
			return "", 0, false
		}
		host, portS = strings.Trim(hostport, "[]"), strconv.Itoa(defaultPort)
	}

	port, err = strconv.Atoi(portS)
	if err != nil || port < 1 || port > 65535 || host == "" {
		return "", 0, false
	}
	return normalizeHost(host), port, true
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}
