package acptest

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	codeAuthRequired   = -32000
	codeInternalError  = -32603
	codeInvalidParams  = -32602
	codeMethodNotFound = -32601

	maxLine = 16 << 20
)

type Opts struct {
	Protocol     int
	NoLoad       bool
	NoResume     bool
	NoHTTP       bool
	AuthRequired bool
	Bypass       bool
	HomeSessions bool
	SessionID    string
	ModeDelay    time.Duration
	Spawn        func(cwd string) (int, error)
	Exit         func(code int)
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`

	mode string
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

type httpHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type mcpServer struct {
	Type    string       `json:"type"`
	Name    string       `json:"name"`
	URL     string       `json:"url"`
	Headers []httpHeader `json:"headers"`
}

type session struct {
	cwd     string
	servers []mcpServer
	model   string
	effort  string
	mode    string
	call    string
	sets    []string
}

type agent struct {
	opts Opts
	w    io.Writer

	writeMu sync.Mutex
	fileMu  sync.Mutex

	mu       sync.Mutex
	nextID   int64
	sessions map[string]*session
	cancels  map[string]context.CancelFunc
	pending  map[string]pendingRequest
}

type pendingRequest struct {
	reply   chan message
	session *session
}

func Serve(r io.Reader, w io.Writer, opts Opts) error {
	if opts.Protocol == 0 {
		opts.Protocol = 1
	}
	if opts.Exit == nil {
		opts.Exit = os.Exit
	}

	a := &agent{
		opts:     opts,
		w:        w,
		sessions: map[string]*session{},
		cancels:  map[string]context.CancelFunc{},
		pending:  map[string]pendingRequest{},
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		var msg message
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			continue
		}
		a.dispatch(ctx, msg)
	}
	return sc.Err()
}

func WritePID(dir string, pid int) error {
	pidDir := filepath.Join(dir, ".fakeacp")
	if err := os.MkdirAll(pidDir, 0o700); err != nil {
		return fmt.Errorf("write pid: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, strconv.Itoa(pid)), nil, 0o600); err != nil {
		return fmt.Errorf("write pid: %w", err)
	}
	return nil
}

func (a *agent) dispatch(ctx context.Context, msg message) {
	switch {
	case msg.Method == "" && msg.ID != nil:
		a.mu.Lock()
		p, ok := a.pending[string(msg.ID)]
		delete(a.pending, string(msg.ID))
		if ok && p.session != nil {
			msg.mode = p.session.mode
		}
		a.mu.Unlock()
		if ok {
			p.reply <- msg
		}

	case msg.ID == nil:
		if msg.Method == "session/cancel" {
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			a.mu.Lock()
			if cancel := a.cancels[p.SessionID]; cancel != nil {
				cancel()
			}
			a.mu.Unlock()
		}

	case msg.Method == "session/prompt":
		a.startPrompt(ctx, msg)

	default:
		result, err := a.handle(msg)
		a.reply(msg.ID, result, err)
	}
}

func (a *agent) handle(msg message) (any, error) {
	switch msg.Method {
	case "initialize":
		return a.initialize(), nil
	case "session/new":
		return a.newSession(msg.Params)
	case "session/load":
		if a.opts.NoLoad {
			return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found"}
		}
		return a.reopen(msg.Params, true)
	case "session/resume":
		if a.opts.NoResume {
			return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found"}
		}
		return a.reopen(msg.Params, false)
	case "session/close":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		a.mu.Lock()
		delete(a.sessions, p.SessionID)
		a.mu.Unlock()
		return struct{}{}, nil
	case "session/set_config_option":
		return a.setConfigOption(msg.Params)
	case "session/set_mode":
		return a.setMode(msg.Params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found"}
	}
}

func (a *agent) initialize() any {
	sessionCaps := map[string]any{"close": struct{}{}}
	if !a.opts.NoResume {
		sessionCaps["resume"] = struct{}{}
	}

	authMethods := []any{}
	if a.opts.AuthRequired {
		authMethods = append(authMethods, map[string]string{"id": "login", "name": "Log in"})
	}

	return map[string]any{
		"protocolVersion": a.opts.Protocol,
		"agentCapabilities": map[string]any{
			"loadSession":         !a.opts.NoLoad,
			"promptCapabilities":  map[string]bool{},
			"mcpCapabilities":     map[string]bool{"http": !a.opts.NoHTTP, "sse": false},
			"sessionCapabilities": sessionCaps,
		},
		"authMethods": authMethods,
		"agentInfo":   map[string]string{"name": "fake-acp", "version": "1.0.0"},
	}
}

func (a *agent) newSession(raw json.RawMessage) (any, error) {
	if a.opts.AuthRequired {
		return nil, &rpcError{Code: codeAuthRequired, Message: "Authentication required"}
	}

	var p struct {
		Cwd        string      `json:"cwd"`
		MCPServers []mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	a.mu.Lock()
	a.nextID++
	id := fmt.Sprintf("sess_%d", a.nextID)
	if a.opts.HomeSessions {
		id = "sess_" + rand.Text()
	}
	id = cmp.Or(a.opts.SessionID, id)
	s := &session{cwd: p.Cwd, servers: p.MCPServers, model: "default", effort: "default", mode: "default", call: "new"}
	a.sessions[id] = s
	a.mu.Unlock()

	if a.opts.HomeSessions {
		if err := writeHomeSession(id); err != nil {
			return nil, &rpcError{Code: codeInternalError, Message: err.Error()}
		}
	}

	return map[string]any{"sessionId": id, "configOptions": configOptions(s), "modes": modes(s.mode, a.opts.Bypass)}, nil
}

func (a *agent) reopen(raw json.RawMessage, replay bool) (any, error) {
	var p struct {
		SessionID  string      `json:"sessionId"`
		Cwd        string      `json:"cwd"`
		MCPServers []mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: err.Error()}
	}
	if a.opts.HomeSessions && !homeSessionExists(p.SessionID) {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown session"}
	}

	s := &session{cwd: p.Cwd, servers: p.MCPServers, model: "default", effort: "default", mode: "default", call: "resume"}
	if replay {
		s.call = "load"
	}
	if mode, err := os.ReadFile(modePath(p.Cwd, p.SessionID)); err == nil {
		s.mode = string(mode)
	}
	a.mu.Lock()
	a.sessions[p.SessionID] = s
	a.mu.Unlock()

	if replay {
		a.update(p.SessionID, map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]string{"type": "text", "text": "earlier reply"},
		})
	}
	return map[string]any{"configOptions": configOptions(s), "modes": modes(s.mode, a.opts.Bypass)}, nil
}

func homeSessionPath(id string) string {
	return filepath.Join(os.Getenv("FAKE_ACP_HOME"), "sessions", filepath.Base(id))
}

func writeHomeSession(id string) error {
	if err := os.MkdirAll(filepath.Dir(homeSessionPath(id)), 0o700); err != nil {
		return err
	}
	return os.WriteFile(homeSessionPath(id), nil, 0o600)
}

func homeSessionExists(id string) bool {
	_, err := os.Stat(homeSessionPath(id))
	return err == nil
}

func (a *agent) setConfigOption(raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.ConfigID == "mode" {
		time.Sleep(a.opts.ModeDelay)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[p.SessionID]
	switch {
	case s == nil:
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown session"}
	case p.ConfigID == "model" && slices.Contains(models, p.Value):
		s.model = p.Value
		if !slices.Contains(efforts(s.model), s.effort) {
			s.effort = "default"
		}
	case p.ConfigID == "effort" && slices.Contains(efforts(s.model), p.Value):
		s.effort = p.Value
	default:
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown " + p.ConfigID + " " + p.Value}
	}
	s.sets = append(s.sets, p.ConfigID+"="+p.Value)
	return map[string]any{"configOptions": configOptions(s)}, nil
}

func (a *agent) setMode(raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
	}
	_ = json.Unmarshal(raw, &p)
	time.Sleep(a.opts.ModeDelay)

	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[p.SessionID]
	known := slices.ContainsFunc(availableModes(a.opts.Bypass), func(m map[string]string) bool { return m["id"] == p.ModeID })
	if s == nil || !known {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid mode"}
	}
	s.mode = p.ModeID
	if err := os.MkdirAll(filepath.Dir(modePath(s.cwd, p.SessionID)), 0o700); err != nil {
		return nil, &rpcError{Code: codeInternalError, Message: err.Error()}
	}
	if err := os.WriteFile(modePath(s.cwd, p.SessionID), []byte(p.ModeID), 0o600); err != nil {
		return nil, &rpcError{Code: codeInternalError, Message: err.Error()}
	}
	return struct{}{}, nil
}

// modePath keeps a session's mode across processes, as a runtime that remembers it across a resume would
func modePath(cwd, session string) string { return filepath.Join(cwd, ".fakeacp", "mode-"+session) }

func modes(current string, bypass bool) map[string]any {
	return map[string]any{"currentModeId": current, "availableModes": availableModes(bypass)}
}

func availableModes(bypass bool) []map[string]string {
	out := []map[string]string{{"id": "default", "name": "Default"}, {"id": "plan", "name": "Plan"}}
	if bypass {
		out = append(out, map[string]string{"id": "bypassPermissions", "name": "Bypass Permissions"})
	}
	return out
}

var models = []string{"default", "fast", "smart"}

func efforts(model string) []string {
	if model == "smart" {
		return []string{"default", "low", "high"}
	}
	return []string{"default", "low"}
}

func configOptions(s *session) []any {
	levels := make([]map[string]string, 0, 3)
	for _, e := range efforts(s.model) {
		levels = append(levels, map[string]string{"value": e, "name": strings.ToUpper(e[:1]) + e[1:]})
	}
	return []any{map[string]any{
		"id":           "model",
		"name":         "Model",
		"category":     "model",
		"type":         "select",
		"currentValue": s.model,
		"options": []map[string]string{
			{"value": "default", "name": "Default", "description": "Fast"},
			{"value": "fast", "name": "Fast"},
			{"value": "smart", "name": "Smart"},
		},
	}, map[string]any{
		"id":           "effort",
		"name":         "Effort",
		"category":     "thought_level",
		"type":         "select",
		"currentValue": s.effort,
		"options":      levels,
	}}
}

func (a *agent) update(sessionID string, fields map[string]any) {
	a.notify("session/update", map[string]any{"sessionId": sessionID, "update": fields})
}

func (a *agent) request(method string, params any, s *session) (id json.RawMessage, reply chan message) {
	a.mu.Lock()
	a.nextID++
	id = json.RawMessage(strconv.FormatInt(a.nextID, 10))
	reply = make(chan message, 1)
	a.pending[string(id)] = pendingRequest{reply: reply, session: s}
	a.mu.Unlock()

	a.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return id, reply
}

func (a *agent) notify(method string, params any) {
	a.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (a *agent) reply(id json.RawMessage, result any, err error) {
	if err == nil {
		a.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		return
	}

	var rpcErr *rpcError
	if !errors.As(err, &rpcErr) {
		rpcErr = &rpcError{Code: codeInternalError, Message: err.Error()}
	}
	a.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcErr})
}

func (a *agent) write(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}

	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_, _ = a.w.Write(append(data, '\n'))
}
