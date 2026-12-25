package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

const (
	maxLine    = 16 << 20
	maxInbound = 16
)

var ErrClosed = errors.New("the agent closed the connection")

type Handler interface {
	SessionUpdate(sessionID string, u Update)
	RequestPermission(ctx context.Context, p RequestPermissionParams) (PermissionOutcome, error)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type inbound struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

type response struct {
	result json.RawMessage
	err    *RPCError
}

type Conn struct {
	r       io.Reader
	w       io.WriteCloser
	handler Handler
	log     *slog.Logger

	writeMu sync.Mutex

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan response
	requests map[string]context.CancelFunc
	inflight int

	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	err       error
	closeOnce sync.Once
	skipped   atomic.Int64
}

func New(r io.Reader, w io.WriteCloser, h Handler, log *slog.Logger) *Conn {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Conn{
		r:        r,
		w:        w,
		handler:  h,
		log:      log,
		pending:  map[int64]chan response{},
		requests: map[string]context.CancelFunc{},
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	go c.read()
	return c
}

func (c *Conn) Done() <-chan struct{} {
	return c.done
}

func (c *Conn) Err() error {
	<-c.done
	return c.err
}

func (c *Conn) Skipped() int64 {
	return c.skipped.Load()
}

func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() { err = c.w.Close() })
	return err
}

func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan response, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	rawID, _ := json.Marshal(id)
	if err := c.write(message{JSONRPC: "2.0", ID: rawID, Method: method, Params: params}); err != nil {
		return fmt.Errorf("send %s: %w", method, err)
	}

	var resp response
	select {
	case resp = <-ch:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		select {
		case resp = <-ch:
		default:
			return fmt.Errorf("%s: %w", method, ErrClosed)
		}
	}

	if resp.err != nil {
		return resp.err
	}
	if result == nil || len(resp.result) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.result, result); err != nil {
		return fmt.Errorf("decode %s result: %w", method, err)
	}
	return nil
}

func (c *Conn) Notify(method string, params any) error {
	if err := c.write(message{JSONRPC: "2.0", Method: method, Params: params}); err != nil {
		return fmt.Errorf("send %s: %w", method, err)
	}
	return nil
}

func (c *Conn) write(m message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.w.Write(data)
	return err
}

func (c *Conn) read() {
	sc := bufio.NewScanner(c.r)
	sc.Buffer(make([]byte, 64<<10), maxLine+1)
	for sc.Scan() {
		c.dispatch(sc.Bytes())
	}

	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			err = fmt.Errorf("a line from the agent is over %d bytes", maxLine)
		}
		c.err = fmt.Errorf("read from the agent: %w", err)
		c.log.Debug("acp connection closed", "err", c.err)
	}

	_ = c.Close()
	c.cancel()
	close(c.done)
}

func (c *Conn) dispatch(line []byte) {
	defer func() {
		if v := recover(); v != nil {
			c.log.Error("recovered from a crash on a message from the agent", "panic", v, "stack", string(debug.Stack()))
		}
	}()

	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}

	var m inbound
	if line[0] != '{' || json.Unmarshal(line, &m) != nil {
		if c.skipped.Add(1) == 1 {
			c.log.Debug("skipped a line from the agent that is not JSON")
		}
		return
	}

	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	switch {
	case m.Method != "" && hasID:
		c.startRequest(m)
	case m.Method != "":
		c.notification(m)
	case hasID:
		c.deliver(m)
	}
}

func (c *Conn) deliver(m inbound) {
	var id int64
	if err := json.Unmarshal(m.ID, &id); err != nil {
		return
	}

	c.mu.Lock()
	ch, ok := c.pending[id]
	c.mu.Unlock()
	if !ok {
		return
	}
	select {
	case ch <- response{result: m.Result, err: m.Error}:
	default:
	}
}

func (c *Conn) notification(m inbound) {
	switch m.Method {
	case "session/update":
		c.sessionUpdate(m.Params)
	case "$/cancel_request":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		c.mu.Lock()
		cancel, ok := c.requests[idKey(p.RequestID)]
		c.mu.Unlock()
		if ok {
			cancel()
		}
	}
}

func (c *Conn) sessionUpdate(params json.RawMessage) {
	var p struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		c.log.Debug("dropped a session update", "err", err)
		return
	}

	u, variant, err := decodeUpdate(p.Update)
	if err != nil {
		c.log.Debug("dropped a session update", "variant", variant)
		return
	}
	if u == nil {
		c.log.Debug("ignored a session update", "variant", variant)
		return
	}
	c.handler.SessionUpdate(p.SessionID, u)
}

func (c *Conn) startRequest(m inbound) {
	if m.Method != "session/request_permission" {
		c.reply(m, nil, &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + m.Method})
		return
	}

	var p RequestPermissionParams
	if err := json.Unmarshal(m.Params, &p); err != nil {
		c.reply(m, nil, &RPCError{Code: CodeInvalidParams, Message: "invalid params"})
		return
	}

	key := idKey(m.ID)
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	if c.inflight == maxInbound {
		c.mu.Unlock()
		cancel()
		c.reply(m, nil, &RPCError{Code: CodeInternalError, Message: "too many requests at once"})
		return
	}
	c.inflight++
	c.requests[key] = cancel
	c.mu.Unlock()

	go func() {
		defer func() {
			c.mu.Lock()
			c.inflight--
			delete(c.requests, key)
			c.mu.Unlock()
			cancel()
		}()

		result, rpcErr := c.permission(ctx, m.Method, p)
		c.reply(m, result, rpcErr)
	}()
}

func (c *Conn) reply(m inbound, result any, rpcErr *RPCError) {
	reply := message{JSONRPC: "2.0", ID: m.ID, Result: result, Error: rpcErr}
	if rpcErr == nil && result == nil {
		reply.Result = struct{}{}
	}
	if err := c.write(reply); err != nil {
		c.log.Debug("could not answer the agent", "method", m.Method, "err", err)
	}
}

func (c *Conn) permission(ctx context.Context, method string, p RequestPermissionParams) (result any, rpcErr *RPCError) {
	defer func() {
		if v := recover(); v != nil {
			c.log.Error("recovered from a crash on a request from the agent", "method", method, "panic", v,
				"stack", string(debug.Stack()))
			result, rpcErr = nil, &RPCError{Code: CodeInternalError, Message: "internal error"}
		}
	}()

	outcome, err := c.handler.RequestPermission(ctx, p)
	if err != nil {
		return nil, &RPCError{Code: CodeInternalError, Message: err.Error()}
	}
	return struct {
		Outcome PermissionOutcome `json:"outcome"`
	}{outcome}, nil
}

func idKey(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return string(raw)
	}
	return buf.String()
}
