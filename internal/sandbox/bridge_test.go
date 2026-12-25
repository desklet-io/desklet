//go:build darwin || linux

package sandbox

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunBridge(t *testing.T) {
	socket := filepath.Join(shortTempDir(t), "up.sock")
	ln, err := net.Listen("unix", socket)
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("bridged " + r.URL.Host))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	port := freePort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	exe, err := os.Executable()
	require.NoError(t, err)

	tests := []struct {
		name     string
		cmd      *exec.Cmd
		wantCode int
		wantOut  string
	}{
		{name: "the child reaches the socket through the port", wantCode: 0,
			cmd: probeChild(t, exe, []ProbeAction{
				{Name: "via bridge", Op: ProbeHTTP, URL: "http://up.test/", Proxy: "http://" + addr},
			}),
			wantOut: `"name":"via bridge","ok":true,"status":200,"out":"bridged up.test"`},
		{name: "the child's exit code is passed on", wantCode: 7, cmd: exec.Command("/bin/sh", "-c", "exit 7")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &strings.Builder{}
			tt.cmd.Stdout = out
			code, err := RunBridge(t.Context(), []Listen{{Addr: addr, Socket: socket}}, tt.cmd)
			require.NoError(t, err)
			assert.Equal(t, tt.wantCode, code)
			assert.Contains(t, out.String(), tt.wantOut)
		})
	}

	o, err := ParseBridgeArgs(BridgeArgs([]Listen{{Addr: addr, Socket: socket}}, []string{"/bin/true", "--x"}))
	require.NoError(t, err)
	assert.Equal(t, BridgeOpts{Listens: []Listen{{Addr: addr, Socket: socket}}, Argv: []string{"/bin/true", "--x"}}, o)

	o, err = ParseBridgeArgs([]string{"--control", "--", "/bin/true", "--control"})
	require.NoError(t, err)
	assert.Equal(t, BridgeOpts{Control: true, Argv: []string{"/bin/true", "--control"}}, o)
}

func TestRunInit_limitsTheRun(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)

	cmd := exec.CommandContext(t.Context(), exe, "host", "sandbox-init", "--", "/bin/sh", "-c", "ps -o nice= -p $$")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.Output()
	require.NoError(t, err)
	assert.Equal(t, "5", strings.TrimSpace(string(out)), "the agent starts at the run's lower priority")
}

func probeChild(t *testing.T, exe string, actions []ProbeAction) *exec.Cmd {
	t.Helper()
	raw, err := json.Marshal(actions)
	require.NoError(t, err)

	cmd := exec.CommandContext(t.Context(), exe)
	cmd.Env = append(os.Environ(), probeEnv+"="+string(raw))
	return cmd
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dsk")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
