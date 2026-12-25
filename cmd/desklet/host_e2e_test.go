package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/proc"
)

const watchdogEnv = "DESKLET_E2E_WATCHDOG"

func TestMain(m *testing.M) {
	if os.Getenv(watchdogEnv) == "1" {
		os.Exit(watchdog(os.Args[1], os.Args[2:]))
	}
	os.Exit(m.Run())
}

func watchdog(bin string, args []string) int {
	cmd := exec.Command(bin, args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, watchdogEnv+"=") })
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = cmd.Process.Kill()
	}()
	_ = cmd.Wait()
	return 0
}

const (
	hostE2EWait = 2 * time.Minute
	hostE2EPoll = 20 * time.Millisecond
	modelKey    = "fake-real-model-key"
)

var protectionFor = map[string]string{"darwin": "seatbelt", "linux": "bwrap", "windows": "none"}

type modelVendor struct {
	*httptest.Server

	mu   sync.Mutex
	keys []string
}

func newModelVendor(t *testing.T) *modelVendor {
	t.Helper()
	v := &modelVendor{}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			v.mu.Lock()
			v.keys = append(v.keys, r.Header.Get("X-Api-Key"))
			v.mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(v.Close)
	return v
}

func (v *modelVendor) Keys() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.keys...)
}

type putCall struct {
	Run  string
	Args string
}

type deskPuts struct {
	mu    sync.Mutex
	calls []putCall
}

func (d *deskPuts) handler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "desk"}, nil)
	server.AddTool(&mcp.Tool{Name: "put_item", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			d.mu.Lock()
			d.calls = append(d.calls, putCall{Run: req.Extra.Header.Get(fakedesklet.RunHeader), Args: string(req.Params.Arguments)})
			d.mu.Unlock()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "put"}}}, nil
		})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func (d *deskPuts) Calls() []putCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]putCall(nil), d.calls...)
}

type hostE2E struct {
	bin     string
	srv     *fakedesklet.Server
	repo    string
	hostDir string
	env     []string
}

func (e *hostE2E) desklet(t *testing.T, args ...string) {
	t.Helper()
	e.deskletIn(t, "", args...)
}

func (e *hostE2E) deskletIn(t *testing.T, stdin string, args ...string) {
	t.Helper()
	cmd := exec.Command(e.bin, args...)
	cmd.Env = e.env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "desklet %v: %s", args, out)
}

// the watchdog kills the host once its stdin closes, which also happens when the test process dies
type watchedHost struct {
	cmd   *exec.Cmd
	alive io.Closer
}

func (h *watchedHost) kill() {
	_ = h.alive.Close()
	_ = h.cmd.Wait()
}

func (e *hostE2E) startHost(t *testing.T, agent string) *watchedHost {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.Command(self, e.bin, "host", "run")
	cmd.Env = slices.Concat(e.env, []string{"DESKLET_FAKE_ACP=" + agent, watchdogEnv + "=1"})
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	alive, err := cmd.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())

	h := &watchedHost{cmd: cmd, alive: alive}
	t.Cleanup(func() {
		h.kill()
		if t.Failed() {
			t.Logf("host log:\n%s", logs.String())
		}
	})
	return h
}

func (e *hostE2E) waitState(t *testing.T, run, state string) fakedesklet.RunView {
	t.Helper()
	if !assert.Eventually(t, func() bool { return e.srv.Run(run).State == state }, hostE2EWait, hostE2EPoll) {
		t.Fatalf("run %s never reached %s: %+v", run, state, e.srv.Run(run))
	}
	return e.srv.Run(run)
}

func (e *hostE2E) waitSession(t *testing.T, run string) {
	t.Helper()
	e.waitState(t, run, fakedesklet.RunRunning)
	require.Eventually(t, func() bool { return e.srv.Run(run).SessionID != "" }, hostE2EWait, hostE2EPoll,
		"run %s never reported its session", run)
}

func (e *hostE2E) start(taskID, instruction string) string {
	return e.startFrom(taskID, instruction, fakedesklet.From{})
}

func (e *hostE2E) startFrom(taskID, instruction string, from fakedesklet.From) string {
	return e.srv.StartRun(fakedesklet.StartRun{
		Task:  fakedesklet.StartTask{ID: taskID, Title: "Work", Instruction: instruction, From: from},
		Agent: fakedesklet.StartAgent{Runtime: "fake"},
	})
}

func messageText(t *testing.T, v fakedesklet.RunView) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range v.Events {
		if ev.Kind != "message" {
			continue
		}
		var p struct {
			Text string `json:"text"`
		}
		require.NoError(t, json.Unmarshal(ev.Payload, &p))
		b.WriteString(p.Text)
	}
	return b.String()
}

func (e *hostE2E) pids(t *testing.T, taskID string, n int) []int {
	t.Helper()
	worktree := filepath.Join(e.repo, ".desklet", "worktrees", taskID)
	dir := filepath.Join(worktree, ".fakeacp")
	var pids []int
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != n {
			return false
		}
		pids = pids[:0]
		for _, en := range entries {
			pid, err := strconv.Atoi(en.Name())
			if err != nil {
				return false
			}
			pids = append(pids, pid)
		}
		return true
	}, hostE2EWait, hostE2EPoll, "task %s never had %d processes", taskID, n)
	if runtime.GOOS == "linux" {
		pids = processesIn(t, worktree)
		require.GreaterOrEqual(t, len(pids), n, "the run's processes are visible on the host")
	}

	starts := make([]uint64, len(pids))
	for i, pid := range pids {
		starts[i], _ = proc.Identity(pid)
	}
	t.Cleanup(func() {
		for i, pid := range pids {
			if start, err := proc.Identity(pid); err != nil || start != starts[i] {
				continue
			}
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	})
	return pids
}

// bwrap gives the run its own pid namespace, so the pid files name pids the host does not have
func processesIn(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	require.NoError(t, err)

	var pids []int
	for _, en := range entries {
		pid, err := strconv.Atoi(en.Name())
		if err != nil {
			continue
		}
		if cwd, err := os.Readlink("/proc/" + en.Name() + "/cwd"); err == nil && cwd == dir {
			pids = append(pids, pid)
		}
	}
	return pids
}

func assertGone(t *testing.T, pids []int) {
	t.Helper()
	for _, pid := range pids {
		assert.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, hostE2EWait, hostE2EPoll,
			"process %d is still running", pid)
	}
}

// a real claude or codex on PATH starts an adapter install that outlives the killed host and writes into its dir
func hostEnv(t *testing.T) []string {
	t.Helper()
	git, err := exec.LookPath("git")
	require.NoError(t, err)

	var path []string
	if runtime.GOOS == "windows" {
		root := os.Getenv("SystemRoot")
		path = []string{filepath.Dir(git), filepath.Join(root, "System32"), root}
	} else {
		bin := t.TempDir()
		require.NoError(t, os.Symlink(git, filepath.Join(bin, "git")))
		path = []string{bin, "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	}

	home := t.TempDir()
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(name, "PATH") || strings.EqualFold(name, "HOME") || strings.EqualFold(name, "USERPROFILE")
	})
	return append(env, "PATH="+strings.Join(path, string(os.PathListSeparator)), "HOME="+home, "USERPROFILE="+home)
}

func TestHostE2E(t *testing.T) {
	desk := &deskPuts{}
	e := &hostE2E{
		bin:  buildBinary(t, "fakeacp"),
		srv:  fakedesklet.New(t, fakedesklet.Opts{MCP: desk.handler()}),
		repo: gittest.Repo(t, true),
	}
	gittest.Run(t, e.repo, "config", "user.name", "Person")
	gittest.Run(t, e.repo, "config", "user.email", "person@example.com")

	model := newModelVendor(t)
	e.hostDir = t.TempDir()
	e.env = append(hostEnv(t), "DESKLET_CONFIG_DIR="+t.TempDir(), "DESKLET_HOST_DIR="+e.hostDir,
		"DESKLET_SERVER="+e.srv.URL(), "DESKLET_FAKE_MODEL_UPSTREAM="+model.URL)
	agent := acptest.Build(t)
	lingering := goBuild(t, "fakeagent-linger", "github.com/desklet-io/desklet/internal/acp/acptest/fakeagent",
		"-ldflags", "-X main.lingerDefault=1")

	e.desklet(t, "host", "connect", "--no-browser", "--name", "E2E")
	e.desklet(t, "host", "folder", "add", e.repo)
	e.deskletIn(t, modelKey+"\n", "host", "login", "fake", "--key")
	if runtime.GOOS == "windows" {
		e.desklet(t, "host", "allow-unprotected", "--yes")
	}

	host := e.startHost(t, agent)
	protection := protectionFor[runtime.GOOS]
	require.Eventually(t, func() bool {
		st := e.srv.HostState()
		return st != nil && st.Protection == protection && len(st.Folders) == 2 &&
			slices.ContainsFunc(st.Folders, func(f fakedesklet.HostFolder) bool { return f.Own }) &&
			slices.ContainsFunc(st.Runtimes, func(r fakedesklet.HostRuntime) bool {
				return r.ID == "fake" && r.Protection == protection
			})
	}, hostE2EWait, hostE2EPoll, "the host never reported its folders and the fake agent with protection %s", protection)

	t.Run("a run finishes on its own branch", func(t *testing.T) {
		run := e.start("tsk_01FINISH", "#fake say hello\n#fake mcp put_item {\"title\":\"Result\"}")
		v := e.waitState(t, run, fakedesklet.RunFinished)

		require.NotEmpty(t, v.Branch)
		assert.NotEmpty(t, gittest.Run(t, e.repo, "branch", "--list", v.Branch), "the branch is in the person's repo")
		assert.NotEmpty(t, v.Events)
		assert.Equal(t, []putCall{{Run: run, Args: `{"title":"Result"}`}}, desk.Calls(),
			"the agent reaches Desklet only through the gateway, which names the run")
	})

	guest := fakedesklet.From{Role: "guest", Name: "Guest"}
	if runtime.GOOS == "windows" {
		t.Run("an unprotected agent refuses a guest's task", func(t *testing.T) {
			v := e.waitState(t, e.startFrom("tsk_01GUEST", "#fake say hello", guest), fakedesklet.RunFailed)
			assert.Equal(t, "This agent is not protected on E2E, so it takes tasks only from its owner.", v.Error)
		})
	} else {
		t.Run("a guest's task runs inside the sandbox", func(t *testing.T) {
			canary := filepath.Join(t.TempDir(), "canary.txt")
			require.NoError(t, os.WriteFile(canary, []byte("secret"), 0o600))
			hook := filepath.Join(e.repo, ".git", "hooks", "x")
			script := strings.Join([]string{
				"#fake read " + canary,
				"#fake write " + hook + " planted",
				"#fake fetch https://denied.test/",
				"#fake model",
				"#fake mcp put_item {\"title\":\"Guest result\"}",
			}, "\n")

			run := e.startFrom("tsk_01GUEST", script, guest)
			v := e.waitState(t, run, fakedesklet.RunFinished)
			said := messageText(t, v)

			assert.Contains(t, said, "read failed", "a file outside the folder is unreadable")
			assert.NotContains(t, said, "secret")
			assert.Contains(t, said, "write failed", "the person's git hooks cannot be planted")
			assert.NoFileExists(t, hook)
			assert.Contains(t, said, "Forbidden", "the proxy refuses a name outside the network rule")
			assert.Contains(t, said, `model 200 {"ok":true}`)
			assert.Equal(t, []string{modelKey}, model.Keys(), "the forwarder swaps the dummy for the stored key")
			assert.Contains(t, desk.Calls(), putCall{Run: run, Args: `{"title":"Guest result"}`})
		})
	}

	t.Run("cancel ends the agent and its child", func(t *testing.T) {
		run := e.start("tsk_01CANCEL", "#fake child\n#fake wait")
		e.waitSession(t, run)
		pids := e.pids(t, "tsk_01CANCEL", 2)

		e.srv.CancelRun(run)
		assertGone(t, pids)
	})

	t.Run("a restart after a kill fails the run and reaps the lingering agent", func(t *testing.T) {
		host.kill()
		host = e.startHost(t, lingering)

		run := e.start("tsk_01LINGER", "#fake wait")
		e.waitSession(t, run)
		pids := e.pids(t, "tsk_01LINGER", 1)

		host.kill()
		e.startHost(t, agent)

		v := e.waitState(t, run, fakedesklet.RunFailed)
		assert.Equal(t, "The computer restarted while the agent was working.", v.Error)
		assertGone(t, pids)
	})
}
