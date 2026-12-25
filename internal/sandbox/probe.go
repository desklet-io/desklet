package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"time"
)

const (
	ProbeRead    = "read"
	ProbeWrite   = "write"
	ProbeRename  = "rename"
	ProbeLink    = "link"
	ProbeConnect = "connect"
	ProbeHTTP    = "http"
	ProbeExec    = "exec"
	ProbeTIOCSTI = "tiocsti"
)

const probeTimeout = 5 * time.Second

type ProbeAction struct {
	Name  string   `json:"name"`
	Op    string   `json:"op"`
	Path  string   `json:"path,omitempty"`
	To    string   `json:"to,omitempty"`
	Addr  string   `json:"addr,omitempty"`
	URL   string   `json:"url,omitempty"`
	Proxy string   `json:"proxy,omitempty"`
	Argv  []string `json:"argv,omitempty"`
}

type ProbeResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Out    string `json:"out,omitempty"`
	Error  string `json:"error,omitempty"`
}

func RunProbe(ctx context.Context, actions []ProbeAction, w io.Writer) error {
	enc := json.NewEncoder(w)
	for _, a := range actions {
		if err := enc.Encode(Probe(ctx, a)); err != nil {
			return fmt.Errorf("write probe result: %w", err)
		}
	}
	return nil
}

func Probe(ctx context.Context, a ProbeAction) ProbeResult {
	out, status, err := probe(ctx, a)
	r := ProbeResult{Name: a.Name, OK: err == nil, Status: status, Out: out}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

func probe(ctx context.Context, a ProbeAction) (out string, status int, err error) {
	switch a.Op {
	case ProbeRead:
		b, err := os.ReadFile(a.Path)
		return string(b), 0, err
	case ProbeWrite:
		return "", 0, os.WriteFile(a.Path, []byte("probe"), 0o600)
	case ProbeRename:
		return "", 0, os.Rename(a.Path, a.To)
	case ProbeLink:
		return "", 0, os.Link(a.Path, a.To)
	case ProbeConnect:
		d := net.Dialer{Timeout: probeTimeout}
		conn, err := d.DialContext(ctx, "tcp", a.Addr)
		if err != nil {
			return "", 0, err
		}
		return "", 0, conn.Close()
	case ProbeHTTP:
		return probeHTTP(ctx, a)
	case ProbeExec:
		if len(a.Argv) == 0 {
			return "", 0, errors.New("probe exec: no command")
		}
		b, err := exec.CommandContext(ctx, a.Argv[0], a.Argv[1:]...).CombinedOutput()
		return string(b), 0, err
	case ProbeTIOCSTI:
		return "", 0, tiocsti(int(os.Stdin.Fd()))
	default:
		return "", 0, fmt.Errorf("unknown probe action %q", a.Op)
	}
}

func probeHTTP(ctx context.Context, a ProbeAction) (out string, status int, err error) {
	proxy, err := url.Parse(a.Proxy)
	if err != nil {
		return "", 0, fmt.Errorf("probe proxy: %w", err)
	}

	client := &http.Client{Timeout: probeTimeout, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, http.NoBody)
	if err != nil {
		return "", 0, fmt.Errorf("probe request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return string(b), resp.StatusCode, err
}
