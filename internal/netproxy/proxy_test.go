package netproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeResolver map[string][]netip.Addr

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := f[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

func loopback(names ...string) fakeResolver {
	r := fakeResolver{}
	for _, n := range names {
		r[n] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	}
	return r
}

func allowAll(netip.Addr) bool { return true }

func startProxy(t *testing.T, opts Opts) (p *Proxy, addr string) {
	t.Helper()
	p = New(opts)
	port, err := p.ServeTCP(t.Context(), "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p, "127.0.0.1:" + strconv.Itoa(port)
}

func proxyClient(proxyAddr string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: proxyAddr}),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
}

func port(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	return u.Port()
}

func rawConnect(t *testing.T, proxyAddr, target string) (status int, body string) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	require.NoError(t, err)
	defer conn.Close()

	_, err = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestProxy_connect(t *testing.T) {
	t.Parallel()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello "+r.Host)
	}))
	defer target.Close()
	tport := port(t, target.URL)

	t.Run("an allowed name dials its resolved address", func(t *testing.T) {
		_, addr := startProxy(t, Opts{
			Allow:      Rule{Domains: []string{"api.vendor.test"}},
			Resolver:   loopback("api.vendor.test"),
			AddrFilter: allowAll,
		})
		resp, err := proxyClient(addr).Get("https://api.vendor.test:" + tport + "/")
		require.NoError(t, err)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "hello api.vendor.test:"+tport, string(body))
	})

	denied := []struct {
		name   string
		rule   Rule
		target string
		reason string
	}{
		{"a name outside the rule", Rule{Domains: []string{"api.vendor.test"}}, "other.test:443",
			"not allowed by this computer's network rule"},
		{"a name on 10.0.0.1 under open", Rule{Any: true}, "lan.test:443", "a local or private address"},
		{"a literal loopback address under open", Rule{Any: true}, "127.0.0.1:" + tport, "a local or private address"},
	}
	resolver := fakeResolver{
		"api.vendor.test": {netip.MustParseAddr("93.184.216.34")},
		"lan.test":        {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1")},
	}
	for _, tt := range denied {
		t.Run(tt.name, func(t *testing.T) {
			_, addr := startProxy(t, Opts{Allow: tt.rule, Resolver: resolver})
			status, body := rawConnect(t, addr, tt.target)
			assert.Equal(t, http.StatusForbidden, status)
			assert.Contains(t, body, tt.reason)
		})
	}
}

func TestProxy_forward(t *testing.T) {
	t.Parallel()
	var gotHost, gotAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotAuth = r.Host, r.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(w, "plain "+r.URL.Path)
	}))
	defer target.Close()
	tport := port(t, target.URL)

	var logs bytes.Buffer
	_, addr := startProxy(t, Opts{
		Allow:      Rule{Domains: []string{"pkg.test"}},
		Resolver:   loopback("pkg.test"),
		AddrFilter: allowAll,
		Log:        slog.New(slog.NewTextHandler(&logs, nil)),
	})

	req, err := http.NewRequest(http.MethodGet, "http://pkg.test:"+tport+"/secret-path", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	resp, err := proxyClient(addr).Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	assert.Equal(t, "plain /secret-path", string(body))
	assert.Equal(t, "pkg.test:"+tport, gotHost)
	assert.Empty(t, gotAuth)
	assert.Contains(t, logs.String(), "msg=allow host=pkg.test port="+tport)
	assert.NotContains(t, logs.String(), "secret-path")

	resp, err = proxyClient(addr).Get("http://other.test:" + tport + "/")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, logs.String(), "msg=deny host=other.test")
}

func TestProxy_secret(t *testing.T) {
	t.Parallel()
	var gotAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()
	tport := port(t, target.URL)

	p := New(Opts{Allow: Rule{Domains: []string{"pkg.test"}}, Resolver: loopback("pkg.test"), AddrFilter: allowAll,
		Secret: "run-secret"})
	proxyPort, err := p.ServeTCP(t.Context(), "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(p.Close)
	addr := "127.0.0.1:" + strconv.Itoa(proxyPort)

	basic := func(user, pass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	refused := []struct{ name, line, auth string }{
		{"CONNECT without the secret", "CONNECT pkg.test:" + tport, ""},
		{"GET with a wrong secret", "GET http://pkg.test:" + tport + "/", basic("desklet", "other-secret")},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", addr)
			require.NoError(t, err)
			defer conn.Close()

			req := tt.line + " HTTP/1.1\r\nHost: pkg.test:" + tport + "\r\n"
			if tt.auth != "" {
				req += "Proxy-Authorization: " + tt.auth + "\r\n"
			}
			_, err = io.WriteString(conn, req+"\r\n")
			require.NoError(t, err)
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, http.StatusProxyAuthRequired, resp.StatusCode)
			assert.Equal(t, `Basic realm="desklet"`, resp.Header.Get("Proxy-Authenticate"))
		})
	}

	tlsTarget := httptest.NewTLSServer(target.Config.Handler)
	defer tlsTarget.Close()
	proxyURL, err := url.Parse(URL(proxyPort, "run-secret"))
	require.NoError(t, err)
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	for _, u := range []string{"http://pkg.test:" + tport + "/", "https://pkg.test:" + port(t, tlsTarget.URL) + "/"} {
		t.Run("the run's own "+u[:strings.IndexByte(u, ':')], func(t *testing.T) {
			resp, err := client.Get(u)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Empty(t, gotAuth, "the secret never reaches the destination")
		})
	}
}

func TestProxy_upstream(t *testing.T) {
	t.Parallel()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "through upstream")
	}))
	defer target.Close()
	tport := port(t, target.URL)

	var mu sync.Mutex
	var seenTarget, seenAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenTarget, seenAuth = r.Host, r.Header.Get("Proxy-Authorization")
		mu.Unlock()

		conn, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, "dial", http.StatusBadGateway)
			return
		}
		client, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go func() {
			_, _ = io.Copy(conn, rw)
			_ = conn.Close()
		}()
		_, _ = io.Copy(client, conn)
		_ = client.Close()
	}))
	defer upstream.Close()

	upURL, err := url.Parse(upstream.URL)
	require.NoError(t, err)
	upURL.User = url.UserPassword("corp", "pw")

	_, addr := startProxy(t, Opts{
		Allow:      Rule{Domains: []string{"api.vendor.test"}},
		Upstream:   func() *url.URL { return upURL },
		Resolver:   loopback("api.vendor.test"),
		AddrFilter: allowAll,
	})
	client := proxyClient(addr)
	resp, err := client.Get("https://api.vendor.test:" + tport + "/")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	client.CloseIdleConnections()

	assert.Equal(t, "through upstream", string(body))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "127.0.0.1:"+tport, seenTarget)
	assert.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("corp:pw")), seenAuth)
}

func TestProxy_onDenied(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var denied []string
	_, addr := startProxy(t, Opts{
		Allow:    Rule{},
		Resolver: fakeResolver{},
		OnDenied: func(host string) {
			mu.Lock()
			denied = append(denied, host)
			mu.Unlock()
		},
	})

	for _, target := range []string{"a.test:443", "a.test:443", "A.test:80", "b.test:443"} {
		status, _ := rawConnect(t, addr, target)
		require.Equal(t, http.StatusForbidden, status)
	}

	mu.Lock()
	assert.Equal(t, []string{"a.test", "b.test"}, denied)
	mu.Unlock()

	for i := range maxDeniedEvents {
		status, _ := rawConnect(t, addr, fmt.Sprintf("n%d.test:443", i))
		require.Equal(t, http.StatusForbidden, status)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, denied, maxDeniedEvents, "a run cannot flood the work log with blocked names")
}

func TestProxy_close(t *testing.T) {
	t.Parallel()
	t.Run("connect", func(t *testing.T) {
		bound := make(chan struct{}, 1)
		hostport := "t.test:" + tcpTarget(t, func(c net.Conn) {
			_, _ = c.Read(make([]byte, 1))
			bound <- struct{}{}
			_, _ = io.Copy(io.Discard, c)
		})
		p, addr := startProxy(t, Opts{
			Allow:      Rule{Domains: []string{"t.test"}},
			Resolver:   loopback("t.test"),
			AddrFilter: allowAll,
		})

		conn, br, status := openTunnel(t, addr, hostport)
		require.Equal(t, http.StatusOK, status)
		_, err := conn.Write(clientHello(t, "t.test"))
		require.NoError(t, err)
		select {
		case <-bound:
		case <-time.After(time.Minute):
			t.Fatal("the hello never reached the target")
		}

		p.Close()

		require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Minute)))
		_, err = br.ReadByte()
		assert.ErrorIs(t, err, io.EOF)
	})

	t.Run("upgraded", func(t *testing.T) {
		hostport := "t.test:" + port(t, "http://"+upgradeEcho(t))
		p, addr := startProxy(t, Opts{
			Allow:      Rule{Domains: []string{"t.test"}},
			Resolver:   loopback("t.test"),
			AddrFilter: allowAll,
		})

		conn, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.SetDeadline(time.Now().Add(time.Minute)))
		_, err = io.WriteString(conn, "GET http://"+hostport+"/ HTTP/1.1\r\nHost: "+hostport+
			"\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
		require.NoError(t, err)
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

		_, err = io.WriteString(conn, "ping")
		require.NoError(t, err)
		buf := make([]byte, 4)
		_, err = io.ReadFull(br, buf)
		require.NoError(t, err)
		require.Equal(t, "ping", string(buf))

		p.Close()

		_, err = br.ReadByte()
		assert.ErrorIs(t, err, io.EOF, "a detached process keeps no network after the run's proxy closes")
	})
}

func upgradeEcho(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := http.ReadRequest(br); err != nil {
					return
				}
				_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: Upgrade\r\n\r\n")
				_, _ = io.Copy(c, br)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestProxy_serveUnix(t *testing.T) {
	t.Parallel()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "over unix")
	}))
	defer target.Close()

	dir, err := os.MkdirTemp("", "np")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "proxy.sock")

	p := New(Opts{Allow: Rule{Domains: []string{"u.test"}}, Resolver: loopback("u.test"), AddrFilter: allowAll})
	require.NoError(t, p.ServeUnix(t.Context(), sock))
	t.Cleanup(p.Close)

	client := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy"}),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Get("http://u.test:" + port(t, target.URL) + "/")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, "over unix", string(body))
}

func tcpTarget(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c)
			}()
		}
	}()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func openTunnel(t *testing.T, proxyAddr, target string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, err = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	require.NoError(t, err)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	require.NoError(t, err)
	_ = resp.Body.Close()
	return conn, br, resp.StatusCode
}

func TestProxy_tunnelLimits(t *testing.T) {
	t.Parallel()
	opts := func(o Opts) Opts {
		o.Allow, o.Resolver, o.AddrFilter = Rule{Domains: []string{"t.test"}}, loopback("t.test"), allowAll
		return o
	}
	quiet := "t.test:" + tcpTarget(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	streaming := "t.test:" + tcpTarget(t, func(c net.Conn) {
		for {
			if _, err := c.Write([]byte{'x'}); err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	t.Run("a run cannot hold more tunnels than the cap", func(t *testing.T) {
		t.Parallel()
		_, addr := startProxy(t, opts(Opts{MaxTunnels: 2}))
		first, _, status := openTunnel(t, addr, quiet)
		require.Equal(t, http.StatusOK, status)
		_, _, status = openTunnel(t, addr, quiet)
		require.Equal(t, http.StatusOK, status)

		_, _, status = openTunnel(t, addr, quiet)
		assert.Equal(t, http.StatusServiceUnavailable, status)

		require.NoError(t, first.Close())
		assert.Eventually(t, func() bool {
			_, _, status := openTunnel(t, addr, quiet)
			return status == http.StatusOK
		}, time.Minute, 20*time.Millisecond, "a closed tunnel frees its slot")
	})

	t.Run("an upgraded connection counts against the cap", func(t *testing.T) {
		t.Parallel()
		_, addr := startProxy(t, opts(Opts{MaxTunnels: 1}))
		hostport := "t.test:" + port(t, "http://"+upgradeEcho(t))
		conn, err := net.Dial("tcp", addr)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		require.NoError(t, conn.SetDeadline(time.Now().Add(time.Minute)))
		_, err = io.WriteString(conn, "GET http://"+hostport+"/ HTTP/1.1\r\nHost: "+hostport+
			"\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
		require.NoError(t, err)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

		_, _, status := openTunnel(t, addr, quiet)
		assert.Equal(t, http.StatusServiceUnavailable, status)
	})

	t.Run("an idle tunnel is closed", func(t *testing.T) {
		t.Parallel()
		_, addr := startProxy(t, opts(Opts{Idle: 100 * time.Millisecond}))
		conn, br, status := openTunnel(t, addr, quiet)
		require.Equal(t, http.StatusOK, status)
		_, err := conn.Write(clientHello(t, "t.test"))
		require.NoError(t, err)

		require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Minute)))
		_, err = br.ReadByte()
		assert.ErrorIs(t, err, io.EOF)
	})

	t.Run("a tunnel moving data one way stays open past the idle time", func(t *testing.T) {
		t.Parallel()
		_, addr := startProxy(t, opts(Opts{Idle: 500 * time.Millisecond}))
		conn, br, status := openTunnel(t, addr, streaming)
		require.Equal(t, http.StatusOK, status)
		_, err := conn.Write(clientHello(t, "t.test"))
		require.NoError(t, err)

		require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Minute)))
		for end := time.Now().Add(time.Second); time.Now().Before(end); {
			_, err := br.ReadByte()
			require.NoError(t, err)
		}
	})
}

func TestProxy_tunnel(t *testing.T) {
	t.Parallel()
	received := make(chan []byte, 1)
	target := "t.test:" + tcpTarget(t, func(c net.Conn) {
		b, _ := io.ReadAll(c)
		received <- b
		_, _ = io.WriteString(c, "seen")
	})
	named := Rule{Domains: []string{"t.test"}}
	match := append(clientHello(t, "t.test"), "after the hello"...)

	tests := []struct {
		name     string
		rule     Rule
		send     []byte
		wantSeen []byte
		wantBack string
		denied   []string
	}{
		{"a hello for the CONNECT name reaches the target unchanged", named, match, match, "seen", nil},
		{"a hello for another name closes the tunnel", named, clientHello(t, "other.test"), nil, "",
			[]string{"other.test"}},
		{"the open rule passes plain bytes", Rule{Any: true}, []byte("plain bytes"), []byte("plain bytes"), "seen", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var denied []string
			_, addr := startProxy(t, Opts{Allow: tt.rule, Resolver: loopback("t.test"), AddrFilter: allowAll,
				OnDenied: func(host string) {
					mu.Lock()
					denied = append(denied, host)
					mu.Unlock()
				}})

			conn, br, status := openTunnel(t, addr, target)
			require.Equal(t, http.StatusOK, status)
			require.NoError(t, conn.SetDeadline(time.Now().Add(time.Minute)))
			_, err := conn.Write(tt.send)
			require.NoError(t, err)
			require.NoError(t, conn.(*net.TCPConn).CloseWrite())

			back, _ := io.ReadAll(br)
			assert.Equal(t, tt.wantBack, string(back))
			select {
			case seen := <-received:
				assert.Equal(t, string(tt.wantSeen), string(seen))
			case <-time.After(time.Minute):
				t.Fatal("the target never saw the tunnel end")
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tt.denied, denied)
		})
	}
}

func TestProxy_hello(t *testing.T) {
	t.Parallel()
	const host = "registry.npmjs.org"
	tests := []struct {
		name   string
		send   []byte
		wantOK bool
		denied []string
	}{
		{"the CONNECT name", hello(sniExt(host)), true, nil},
		{"another name", hello(sniExt("evil.example")), false, []string{"evil.example"}},
		{"another name that is not a host name", hello(sniExt("evil\x1b[2J")), false, []string{host}},
		{"an encrypted hello", hello(sniExt(host), ext(extEncryptedName, []byte{0})), false, []string{host}},
		{"a silent client", nil, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			var denied []string
			p := New(Opts{
				Allow:    Rule{Domains: []string{host}},
				Idle:     100 * time.Millisecond,
				OnDenied: func(h string) { denied = append(denied, h) },
				Log:      slog.New(slog.NewTextHandler(&logs, nil)),
			})

			client, server := net.Pipe()
			defer server.Close()
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				if len(tt.send) > 0 {
					_, _ = client.Write(tt.send)
				}
			}()

			raw, ok := p.hello(t.Context(), server, server, host, 443)
			_ = client.Close()
			<-sent

			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, tt.send, raw)
			}
			assert.Equal(t, tt.denied, denied)
			for _, h := range tt.denied {
				assert.Contains(t, logs.String(), "msg=deny host="+h)
			}
		})
	}
}
