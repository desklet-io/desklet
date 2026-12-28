package host

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const poll = 20 * time.Millisecond

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type hostHarness struct {
	srv     *fakedesklet.Server
	desk    *deskMCP
	dir     *hoststate.Dir
	repo    string
	logs    *logBuffer
	spec    runtimes.Spec
	protect Evaluator
	poll    time.Duration
	tokens  []string
}

func newHostHarness(t *testing.T) *hostHarness {
	t.Helper()
	hh := &hostHarness{repo: gittest.Repo(t, true), desk: &deskMCP{}, logs: &logBuffer{}, protect: evalFunc(unprotected)}
	excludeFake(t, hh.repo)
	hh.desk.srv = func() *fakedesklet.Server { return hh.srv }
	hh.srv = fakedesklet.New(t, fakedesklet.Opts{MCP: hh.desk.handler()})

	var err error
	hh.dir, err = hoststate.Open(t.TempDir())
	require.NoError(t, err)

	_, err = hh.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		now := time.Now()
		c.Name, c.UnprotectedAllowedAt = "Mac", &now
		c.Folders = []hoststate.Folder{{Path: hh.repo, Label: "repo", Git: true, InPlace: true}}
		return nil
	})
	require.NoError(t, err)

	hh.spec = runtimes.Spec{
		ID: "fake", Name: "Fake agent", Program: acptest.Build(t), VersionArgs: []string{"--version"},
		NativeArgs: []string{}, HomeEnv: "FAKE_ACP_HOME",
		SignedIn: func(context.Context, runtimes.Run, string) bool { return true },
	}
	hh.connect(t)
	return hh
}

func (hh *hostHarness) connect(t *testing.T) {
	t.Helper()
	hh.signIn(t)
	_, err := hh.dir.NewConnection()
	require.NoError(t, err)
}

func (hh *hostHarness) signIn(t *testing.T) {
	t.Helper()
	access, refresh := hh.srv.IssueHostTokens()
	hh.tokens = append(hh.tokens, access, refresh)
	require.NoError(t, hh.dir.Store().Save(credentials.Credentials{
		Server: hh.srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))
}

func (hh *hostHarness) run(t *testing.T) {
	t.Helper()
	done, cancel := hh.start(t, func(*Opts) {})
	t.Cleanup(func() {
		cancel()
		require.NoError(t, waitDone(t, done))
	})
}

func (hh *hostHarness) start(t *testing.T, set func(*Opts)) (<-chan error, context.CancelFunc) {
	t.Helper()
	opts := Opts{
		Dir: hh.dir, Log: slog.New(slog.NewTextHandler(hh.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Version: "1.0.0", Specs: []runtimes.Spec{hh.spec}, SyncWait: time.Second, SyncGap: time.Millisecond,
		ConnPoll: poll, ConfigPoll: poll,
		Heartbeat: time.Minute, Backoff: time.Millisecond, Protection: hh.protect, RuntimePoll: hh.poll,
		Forge: fakeForge{state: forge.StateReady},
	}
	set(&opts)
	h := New(opts)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	return done, cancel
}

func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(runWait):
		t.Fatal("the host did not stop")
		return nil
	}
}

func (hh *hostHarness) waitReported(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return hh.srv.HostState() != nil }, runWait, poll)
}

func (hh *hostHarness) waitState(t *testing.T, run, state string) {
	t.Helper()
	require.Eventually(t, func() bool { return hh.srv.Run(run).State == state }, runWait, poll,
		"run %s never reached %s", run, state)
}

func (hh *hostHarness) waitAcked(t *testing.T, seq int64) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, a := range hh.srv.Acks() {
			if a == seq {
				return true
			}
		}
		return false
	}, runWait, poll, "command %d was never acked", seq)
}

func lastSeq(srv *fakedesklet.Server) int64 {
	cmds := srv.Commands()
	return cmds[len(cmds)-1].Seq
}

func TestHost_Run(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.run(t)
	hh.waitReported(t)

	st := hh.srv.HostState()
	assert.Equal(t, "Mac", st.Name)
	assert.Equal(t, "none", st.Protection)
	assert.Equal(t, []string{hostapi.FeatureCopy, hostapi.FeatureRemove, hostapi.FeatureStopAsking, hostapi.FeatureAuthors,
		hostapi.FeatureDeliver, hostapi.FeatureAgentAccess, hostapi.FeatureDeskOnly}, st.Features,
		"the server asks the copy question, sends a removal and offers stop asking only to a host that handles them")
	require.NotNil(t, st.Git)
	assert.Regexp(t, `^\d+\.\d+`, st.Git.Version, "the browser explains a git too old to deliver")
	assert.Equal(t, string(forge.StateReady), st.GH)
	require.Len(t, st.Runtimes, 1)
	assert.Equal(t, "fake", st.Runtimes[0].ID)
	require.Len(t, st.Folders, 1)
	assert.Equal(t, display.ReportPath(mustHome(t), hh.repo), st.Folders[0].Path)
	require.Eventually(t, func() bool { return len(hh.srv.HostState().Runtimes[0].Models) == 2 }, runWait, poll,
		"the offered models are reported")

	const agentText = "hello-9d2c"
	run := hh.srv.StartRun(startRun("#fake say " + agentText +
		"\n#fake ask Edit a.go\n#fake mcp put_item {\"title\":\"Result\"}"))
	require.Eventually(t, func() bool { return len(hh.srv.Run(run).Requests) == 1 }, runWait, poll)
	hh.srv.Answer(run, hh.srv.Run(run).Requests[0].Ref, "allow", "")
	hh.waitState(t, run, fakedesklet.RunFinished)

	v := hh.srv.Run(run)
	assert.Equal(t, fakedesklet.RequestAnswered, v.Requests[0].State)
	assert.Contains(t, strings.ReplaceAll(eventTexts(t, v, "message"), "|", ""), agentText)
	assert.Equal(t, []mcpCall{{Tool: "put_item", Run: run, Args: `{"title":"Result"}`}}, hh.desk.Calls())
	hh.waitAcked(t, lastSeq(hh.srv))

	status, err := hh.dir.LoadStatus()
	require.NoError(t, err)
	assert.Equal(t, hoststate.StateRunning, status.State)
	assert.Equal(t, hh.srv.HostID(), status.Host.ID)

	logs := hh.logs.String()
	for _, secret := range append(hh.tokens, agentText, "/mcp/") {
		assert.NotContains(t, logs, secret, "host.log never holds a token, the gateway URL, a prompt or agent text")
	}
}

func TestHost_configChange(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.run(t)
	hh.waitReported(t)

	other := gittest.Repo(t, false)
	_, err := hh.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		c.Folders = append(c.Folders, hoststate.Folder{Path: other, Label: "other", Deliver: hoststate.DeliverMerge})
		return nil
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return len(hh.srv.HostState().Folders) == 2 }, runWait, poll,
		"a folder added while the host runs is reported")
	folders := hh.srv.HostState().Folders
	assert.Equal(t, []string{"pr", "merge"}, []string{folders[0].Deliver, folders[1].Deliver},
		"a folder without a limit allows pull requests, and a set limit reaches the delivery panel")
}

func TestHost_branches(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	_, err := hh.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		c.Folders[0].InPlace = false
		return nil
	})
	require.NoError(t, err)
	done, cancel := hh.start(t, func(o *Opts) { o.BranchPoll = poll })
	t.Cleanup(func() {
		cancel()
		require.NoError(t, waitDone(t, done))
	})
	hh.waitReported(t)

	require.NotNil(t, hh.srv.HostState().Folders[0].Branches)
	assert.Equal(t, []string{"master"}, hh.srv.HostState().Folders[0].Branches.Names)
	assert.Equal(t, "master", hh.srv.HostState().Folders[0].Branches.Head)

	gittest.Run(t, hh.repo, "branch", "feature")
	require.Eventually(t, func() bool {
		return slices.Contains(hh.srv.HostState().Folders[0].Branches.Names, "feature")
	}, runWait, poll)
	assert.ElementsMatch(t, []string{"master", "feature"}, hh.srv.HostState().Folders[0].Branches.Names)
}

func TestHost_safePath(t *testing.T) {
	hh := newHostHarness(t)
	added := t.TempDir()
	t.Setenv("PATH", strings.Join([]string{filepath.Join(hh.repo, "bin"), filepath.Join(added, "bin"),
		os.Getenv("PATH")}, string(os.PathListSeparator)))

	var mu sync.Mutex
	var paths []string
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(paths) == 0 {
			return ""
		}
		return paths[len(paths)-1]
	}
	done, cancel := hh.start(t, func(o *Opts) {
		o.SetPath = func(p string) {
			mu.Lock()
			defer mu.Unlock()
			paths = append(paths, p)
		}
	})
	t.Cleanup(func() {
		cancel()
		require.NoError(t, waitDone(t, done))
	})

	require.Eventually(t, func() bool { return last() != "" }, runWait, poll)
	assert.NotContains(t, filepath.SplitList(last()), filepath.Join(hh.repo, "bin"),
		"a folder's programs never run outside the sandbox")
	assert.Contains(t, filepath.SplitList(last()), filepath.Join(added, "bin"))
	hh.waitReported(t)

	_, err := hh.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		c.Folders = append(c.Folders, hoststate.Folder{Path: added, Label: "added"})
		return nil
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return !slices.Contains(filepath.SplitList(last()), filepath.Join(added, "bin"))
	}, runWait, poll, "a folder added while the host runs leaves the PATH too")
	assert.Contains(t, hh.logs.String(), "left a PATH folder out")
}

func TestHost_removeFolder(t *testing.T) {
	t.Parallel()

	t.Run("removed", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		hh.run(t)
		hh.waitReported(t)

		fld := hh.srv.FolderID(display.ReportPath(mustHome(t), hh.repo))
		require.NotEmpty(t, fld)
		hh.srv.EnqueueCommand(hostapi.KindRemove, "", map[string]string{"folder": fld})

		require.Eventually(t, func() bool { return len(hh.srv.HostState().Folders) == 0 }, runWait, poll,
			"the computer reports its folders without the removed one")
		cfg, err := hh.dir.LoadConfig()
		require.NoError(t, err)
		assert.Empty(t, cfg.Folders)
		assert.DirExists(t, hh.repo, "the files stay on the computer")
	})

	t.Run("a refusal is reported again until it reaches Desklet", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		hh.run(t)
		hh.waitReported(t)
		require.Eventually(t, func() bool { return len(hh.srv.HostState().Runtimes[0].Models) == 2 }, runWait, poll)

		hh.srv.FailNext(http.MethodPut, fakedesklet.HostPrefix+"/state", http.StatusServiceUnavailable, "", nil)
		hh.srv.EnqueueCommand(hostapi.KindRemove, "", map[string]string{"folder": "fld_unknown"})

		const failed, reported = "could not report the state", "reported the state to Desklet"
		require.Eventually(t, func() bool {
			logs := hh.logs.String()
			i := strings.Index(logs, failed)
			return i >= 0 && strings.Contains(logs[i:], reported)
		}, runWait, poll, "the unchanged folder list is reported again, with retries")
		assert.Len(t, hh.srv.HostState().Folders, 1)
	})
}

func TestHost_protectionRetry(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	var calls atomic.Int32
	hh.protect = evalFunc(func(ctx context.Context) Evaluation {
		if calls.Add(1) == 1 {
			return unprotected(ctx)
		}
		return Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	})
	hh.poll = poll
	hh.run(t)

	require.Eventually(t, func() bool {
		st := hh.srv.HostState()
		return st != nil && st.Protection == "seatbelt"
	}, runWait, poll, "a failed self-test is checked again, so one glitch does not leave the computer unprotected")
}

func TestHost_transientErrors(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.srv.FailNext(http.MethodGet, fakedesklet.HostPrefix+"/sync", http.StatusServiceUnavailable, "", nil)
	hh.srv.FailNext(http.MethodPost, fakedesklet.HostPrefix+"/commands/ack", http.StatusServiceUnavailable, "", nil)
	hh.run(t)
	hh.waitReported(t)

	run := hh.srv.StartRun(startRun("#fake say done"))
	hh.waitState(t, run, fakedesklet.RunFinished)
	hh.waitAcked(t, lastSeq(hh.srv))

	starts := 0
	for _, p := range statePosts(t, hh.srv.Run(run)) {
		if p["runtime_session_id"] != nil {
			starts++
		}
	}
	assert.Equal(t, 1, starts, "the start ran once")
}

func TestHost_savedCursor(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	first := hh.srv.StartRun(startRun("#fake say first"))
	seq := lastSeq(hh.srv)
	require.NoError(t, hh.dir.SaveSync(hoststate.Sync{HostID: hh.srv.HostID(), Cursor: seq,
		PendingAcks: []hostapi.Ack{{Seq: seq, Result: hostapi.AckApplied}}}))

	hh.run(t)
	hh.waitReported(t)
	hh.waitAcked(t, seq)

	second := hh.srv.StartRun(startRun("#fake say second"))
	hh.waitState(t, second, fakedesklet.RunFinished)
	assert.Equal(t, fakedesklet.RunStarting, hh.srv.Run(first).State, "a start below the saved cursor is not run again")
}

func TestHost_disconnect(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.run(t)
	hh.waitReported(t)

	run := hh.srv.StartRun(startRun("#fake child\n#fake wait"))
	hh.waitState(t, run, fakedesklet.RunRunning)
	require.Eventually(t, func() bool { return len(pidsIfAny(t, hh.repo)) == 2 }, runWait, poll)
	posts := len(statePosts(t, hh.srv.Run(run)))

	hh.srv.DisconnectHost()
	require.Eventually(t, func() bool {
		s, err := hh.dir.LoadStatus()
		return err == nil && s.State == hoststate.StateConnectAgain
	}, runWait, poll)

	for _, pid := range pids(t, hh.repo) {
		require.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, runWait, poll,
			"process %d is still running", pid)
	}
	runs, err := hh.dir.Runs()
	require.NoError(t, err)
	assert.Empty(t, runs)
	assert.Len(t, statePosts(t, hh.srv.Run(run)), posts, "a disconnected computer posts nothing")

	oldHost := hh.srv.HostID()
	hh.connect(t)
	require.Eventually(t, func() bool { return hh.srv.HostState() != nil }, runWait, poll)
	require.NotEqual(t, oldHost, hh.srv.HostID())

	next := hh.srv.StartRun(startRun("#fake say again"))
	require.Equal(t, int64(1), lastSeq(hh.srv))
	hh.waitState(t, next, fakedesklet.RunFinished)
}

func TestHost_replaced(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	done, cancel := hh.start(t, func(*Opts) {})
	t.Cleanup(func() {
		cancel()
		require.NoError(t, waitDone(t, done))
	})
	hh.waitReported(t)

	run := hh.srv.StartRun(startRun("#fake child\n#fake wait"))
	hh.waitState(t, run, fakedesklet.RunRunning)
	require.Eventually(t, func() bool { return len(pidsIfAny(t, hh.repo)) == 2 }, runWait, poll)

	hh.srv.ReplaceHostSession()
	require.Eventually(t, func() bool {
		s, err := hh.dir.LoadStatus()
		return err == nil && s.State == hoststate.StateReplaced
	}, runWait, poll)
	for _, pid := range pids(t, hh.repo) {
		require.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, runWait, poll,
			"process %d is still running", pid)
	}

	calls := hh.srv.HostCalls()
	assert.Never(t, func() bool { return hh.srv.HostCalls() != calls }, 10*poll, poll,
		"a replaced host calls Desklet no more, so the two never take turns")
	select {
	case err := <-done:
		t.Fatalf("a replaced host stays idle instead of exiting into a service restart: %v", err)
	default:
	}

	require.NoError(t, hh.dir.Store().Delete())
	// the generation goes first, or the host can start a session on the new token and the old generation
	_, err := hh.dir.NewConnection()
	require.NoError(t, err)
	hh.signIn(t)
	require.Eventually(t, func() bool { return hh.srv.HostState() != nil }, runWait, poll)
	next := hh.srv.StartRun(startRun("#fake say again"))
	hh.waitState(t, next, fakedesklet.RunFinished)
}

func TestHost_updateRequired(t *testing.T) {
	t.Parallel()

	updateRequired := func(hh *hostHarness) *hoststate.Update {
		s, err := hh.dir.LoadStatus()
		if err != nil || s.UpdateRequired == nil {
			return nil
		}
		u := *s.UpdateRequired
		u.Generation = ""
		return &u
	}
	refused := &hoststate.Update{Version: "1.0.0", Minimum: "2.0.0"}

	t.Run("a 426 stops the runs until the minimum allows the host again", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		done, cancel := hh.start(t, func(o *Opts) { o.GOOS, o.UpdateRetry = "linux", 50*time.Millisecond })
		t.Cleanup(func() {
			cancel()
			require.NoError(t, waitDone(t, done))
		})
		hh.waitReported(t)
		assert.Regexp(t, `^desklet/1\.0\.0 \(\w+; \w+\)$`, hh.srv.HostUserAgent())

		run := hh.srv.StartRun(startRun("#fake child\n#fake wait"))
		hh.waitState(t, run, fakedesklet.RunRunning)
		require.Eventually(t, func() bool { return len(pidsIfAny(t, hh.repo)) == 2 }, runWait, poll)

		hh.srv.SetHostMinVersion("2.0.0")
		require.Eventually(t, func() bool { return assert.ObjectsAreEqual(refused, updateRequired(hh)) }, runWait, poll)
		for _, pid := range pids(t, hh.repo) {
			require.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, runWait, poll,
				"process %d is still running", pid)
		}
		_, err := hh.dir.Store().Load()
		require.NoError(t, err, "an old host keeps its connection")

		hh.srv.SetHostMinVersion("1.0.0")
		require.Eventually(t, func() bool { return updateRequired(hh) == nil }, runWait, poll,
			"the retry clears the record once the host is allowed")
		next := hh.srv.StartRun(startRun("#fake say again"))
		hh.waitState(t, next, fakedesklet.RunFinished)
	})

	for _, tc := range []struct {
		name    string
		replace bool
		update  func(t *testing.T, exe string)
	}{
		{name: "a replaced service file", replace: true, update: func(t *testing.T, exe string) {
			require.NoError(t, os.WriteFile(exe+".new", []byte("new"), 0o700))
			require.NoError(t, os.Rename(exe+".new", exe))
		}},
		{name: "a removed service file", update: func(t *testing.T, exe string) { require.NoError(t, os.Remove(exe)) }},
	} {
		t.Run(tc.name+" exits so the service starts the new binary", func(t *testing.T) {
			t.Parallel()

			if tc.replace && runtime.GOOS == "windows" {
				t.Skip("windows reads the file id of an os.Stat lazily by path, and its host never waits for a new exe")
			}
			hh := newHostHarness(t)
			exe := filepath.Join(t.TempDir(), "desklet")
			require.NoError(t, os.WriteFile(exe, []byte("old"), 0o700))
			hh.srv.SetHostMinVersion("2.0.0")
			done, cancel := hh.start(t, func(o *Opts) { o.GOOS, o.ServiceExe = "darwin", exe })
			defer cancel()
			require.Eventually(t, func() bool { return updateRequired(hh) != nil }, runWait, poll)

			tc.update(t, exe)
			assert.ErrorIs(t, waitDone(t, done), errUpdated, "a non-zero exit makes launchd and systemd restart it")
		})
	}

	t.Run("on windows the host exits 0 so the exe can be replaced", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		hh.srv.SetHostMinVersion("2.0.0")
		done, cancel := hh.start(t, func(o *Opts) { o.GOOS = "windows" })
		defer cancel()

		require.NoError(t, waitDone(t, done))
		assert.Equal(t, refused, updateRequired(hh))
	})

	t.Run("a new connection ends the wait for an update", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		first, err := hh.dir.LoadConnection()
		require.NoError(t, err)
		hh.srv.SetHostMinVersion("2.0.0")
		done, cancel := hh.start(t, func(o *Opts) { o.GOOS, o.UpdateRetry = "linux", time.Hour })
		t.Cleanup(func() {
			cancel()
			require.NoError(t, waitDone(t, done))
		})
		require.Eventually(t, func() bool { return updateRequired(hh) != nil }, runWait, poll)
		st, err := hh.dir.LoadStatus()
		require.NoError(t, err)
		assert.Equal(t, first.Generation, st.UpdateRequired.Generation, "connect ignores a record of the old connection")

		hh.srv.SetHostMinVersion("")
		hh.connect(t)
		require.Eventually(t, func() bool { return updateRequired(hh) == nil }, runWait, poll,
			"the host reports under the new connection without waiting out the retry")
	})
}

func TestHost_unknownCommand(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.run(t)
	hh.waitReported(t)

	seq := hh.srv.EnqueueCommand("park", "run_x", map[string]string{"run": "run_x"})
	hh.waitAcked(t, seq)
	assert.Equal(t, hostapi.AckUnsupported, hh.srv.AckResult(seq).Result,
		"Desklet learns which commands this version skips")
	assert.Contains(t, hh.logs.String(), `kind=park`)
}

func TestHomeText(t *testing.T) {
	t.Parallel()

	home := filepath.Join(string(filepath.Separator), "Users", "ann")
	sep := string(filepath.Separator)
	text := "open " + filepath.Join(home, "app", ".git", "index.lock") + ": file exists; " + home + "a" + sep + "x"
	assert.Equal(t, "open ~"+sep+filepath.Join("app", ".git", "index.lock")+": file exists; "+home+"a"+sep+"x",
		homeText(home, text))
}

func mustHome(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	return home
}

func TestHost_tidy(t *testing.T) {
	t.Parallel()

	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	old, err := dir.RunLogPath("run_old")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(old), 0o700))
	require.NoError(t, os.WriteFile(old, []byte("x"), 0o600))
	aged := time.Now().Add(-runLogKeep - time.Hour)
	require.NoError(t, os.Chtimes(old, aged, aged))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := New(Opts{Dir: dir, Tidy: 10 * time.Millisecond})
	go h.tidy(ctx)

	require.Eventually(t, func() bool { _, err := os.Stat(old); return os.IsNotExist(err) }, runWait, poll,
		"a run log ages out while the host keeps running")
}

func TestHost_backOff(t *testing.T) {
	t.Parallel()

	t.Run("a host that keeps crashing waits before it starts again", func(t *testing.T) {
		dir, err := hoststate.Open(t.TempDir())
		require.NoError(t, err)
		logs := &logBuffer{}
		h := New(Opts{Dir: dir, Log: slog.New(slog.NewTextHandler(logs, nil)), CrashWait: 50 * time.Millisecond,
			Protection: evalFunc(unprotected)})

		for range quickCrashes + 1 {
			require.True(t, h.backOff(t.Context()))
		}
		assert.Equal(t, 1, strings.Count(logs.String(), "waiting before it starts again"),
			"only the start after three quick crashes waits")
	})

	t.Run("a clean stop forgets the earlier starts", func(t *testing.T) {
		t.Parallel()

		hh := newHostHarness(t)
		for range quickCrashes + 1 {
			_, err := hh.dir.RecordStart(time.Now(), time.Now().Add(-crashWindow))
			require.NoError(t, err)
		}
		done, cancel := hh.start(t, func(o *Opts) { o.CrashWait = time.Millisecond })
		hh.waitReported(t)
		cancel()
		require.NoError(t, waitDone(t, done))

		n, err := hh.dir.RecordStart(time.Now(), time.Now().Add(-crashWindow))
		require.NoError(t, err)
		assert.Equal(t, 1, n)
	})
}
