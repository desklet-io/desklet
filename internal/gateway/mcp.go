package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
)

const textBlocked = "Desklet's tools are off while the report is written."

var outputTools = []string{"put_item", "complete_upload"}

type runCalls struct {
	outputs int
	blocked bool
}

type rpcCall struct {
	ID     json.RawMessage
	Method string
	Name   string
}

func (g *Gateway) Outputs(run string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.runs[run]; e != nil {
		return e.calls.outputs
	}
	return 0
}

func (g *Gateway) Block(run string) {
	g.setBlocked(run, true)
}

func (g *Gateway) Unblock(run string) {
	g.setBlocked(run, false)
}

func (g *Gateway) setBlocked(run string, blocked bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e := g.runs[run]; e != nil {
		e.calls.blocked = blocked
	}
}

func (g *Gateway) admit(w http.ResponseWriter, r *http.Request, run string, body []byte) bool {
	calls, parsed := parseCalls(body)
	tools, outputs := 0, 0
	for _, c := range calls {
		if c.Method != "tools/call" {
			continue
		}
		tools++
		if slices.Contains(outputTools, c.Name) {
			outputs++
		}
	}

	g.mu.Lock()
	e := g.runs[run]
	blocked := e != nil && e.calls.blocked && (tools > 0 || !parsed)
	if e != nil && !blocked {
		e.calls.outputs += outputs
	}
	g.mu.Unlock()

	if e == nil {
		http.NotFound(w, r)
		return false
	}
	if blocked {
		writeBlocked(w, calls, bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")))
	}
	return !blocked
}

func parseCalls(body []byte) ([]rpcCall, bool) {
	var raws []json.RawMessage
	if json.Unmarshal(body, &raws) != nil {
		raws = []json.RawMessage{body}
	}

	calls := make([]rpcCall, 0, len(raws))
	for _, raw := range raws {
		c, ok := parseCall(raw)
		if !ok {
			return nil, false
		}
		calls = append(calls, c)
	}
	return calls, true
}

// map keys keep their exact case, as the MCP server reads them; struct fields would match "METHOD" too
func parseCall(raw json.RawMessage) (rpcCall, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return rpcCall{}, false
	}

	c := rpcCall{ID: m["id"]}
	if method, ok := m["method"]; ok && json.Unmarshal(method, &c.Method) != nil {
		return rpcCall{}, false
	}

	var params map[string]json.RawMessage
	if json.Unmarshal(m["params"], &params) == nil {
		_ = json.Unmarshal(params["name"], &c.Name)
	}
	return c, true
}

func writeBlocked(w http.ResponseWriter, calls []rpcCall, batch bool) {
	type rpcError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	type rpcReply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   rpcError        `json:"error"`
	}

	var replies []rpcReply
	for _, c := range calls {
		if len(c.ID) > 0 && string(c.ID) != "null" {
			replies = append(replies, rpcReply{JSONRPC: "2.0", ID: c.ID, Error: rpcError{Code: -32000, Message: textBlocked}})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	switch {
	case len(replies) == 0:
		w.WriteHeader(http.StatusAccepted)
	case batch:
		_ = json.NewEncoder(w).Encode(replies)
	default:
		_ = json.NewEncoder(w).Encode(replies[0])
	}
}
