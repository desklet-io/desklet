package gateway

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGateway_outputsAndBlock(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	u := add(t, g, "run_1", nil).MCP
	hdr := map[string]string{"Content-Type": "application/json"}

	put := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"put_item","arguments":{}}}`
	batch := `[{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"complete_upload"}},` +
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_desk"}}]`
	require.Equal(t, http.StatusOK, post(t, http.MethodPost, u, hdr, put).status)
	require.Equal(t, http.StatusOK, post(t, http.MethodPost, u, hdr, batch).status)
	require.Equal(t, http.StatusOK, post(t, http.MethodPost, u, hdr, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`).status)
	assert.Equal(t, 2, g.Outputs("run_1"))
	assert.Len(t, up.Calls(), 3)

	g.Block("run_1")
	resp := post(t, http.MethodPost, u, hdr, put)
	require.Equal(t, http.StatusOK, resp.status)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"`+textBlocked+`"}}`, resp.body)

	resp = post(t, http.MethodPost, u, hdr, batch)
	assert.JSONEq(t, `[{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"`+textBlocked+`"}},`+
		`{"jsonrpc":"2.0","id":3,"error":{"code":-32000,"message":"`+textBlocked+`"}}]`, resp.body)

	cased := `{"jsonrpc":"2.0","id":6,"method":"tools/call","METHOD":"ping","params":{"name":"put_item"}}`
	assert.Contains(t, post(t, http.MethodPost, u, hdr, cased).body, textBlocked)
	post(t, http.MethodPost, u, hdr, `{"jsonrpc":"2.0","id":7,"method":`)

	require.Equal(t, http.StatusOK, post(t, http.MethodPost, u, hdr, `{"jsonrpc":"2.0","id":5,"method":"ping"}`).status)
	assert.Len(t, up.Calls(), 4, "a blocked run still reaches Desklet for calls that are not tools, and only for those")
	assert.Equal(t, 2, g.Outputs("run_1"), "a refused put_item is not an output")

	g.Unblock("run_1")
	require.Equal(t, http.StatusOK, post(t, http.MethodPost, u, hdr, put).status)
	assert.Equal(t, 3, g.Outputs("run_1"))

	add(t, g, "run_1", nil)
	assert.Equal(t, 3, g.Outputs("run_1"), "an agent started again keeps the run's outputs, so the report still runs")

	g.Remove("run_1")
	assert.Zero(t, g.Outputs("run_1"))
}
