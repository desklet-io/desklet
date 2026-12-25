package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/cli"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestResolveVersion(t *testing.T) {
	t.Run("ldflags value wins", func(t *testing.T) {
		orig := revision
		t.Cleanup(func() { revision = orig })
		revision = "v1.2.3"
		assert.Equal(t, "v1.2.3", resolveVersion())
	})

	t.Run("fallback is unknown, a module version or a short vcs revision", func(t *testing.T) {
		assert.Regexp(t, `^(unknown|v\d+\.\d+\.\d+\S*|[0-9a-f]{7})$`, resolveVersion())
	})
}

type runResult struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, args ...string) runResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Run(t.Context(), args, strings.NewReader(""), &stdout, &stderr, "test")
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func TestRun_endToEnd(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	configDir := t.TempDir()
	store := credentials.NewStore(configDir)

	shared := srv.AddItem(fakedesklet.Item{Title: "memo", Body: "shared text"})
	srv.AddShare("apple-banana-cherry-date", "tok_e2e", []string{shared.ID})
	task := srv.AddTask(fakedesklet.Task{Title: "Summarize the memo", Inputs: []string{shared.ID}})

	var outputs []string
	tokens := map[string]bool{}
	step := func(t *testing.T, args ...string) runResult {
		t.Helper()
		res := run(t, append(append([]string{"--config-dir", configDir, "--server", srv.URL()}, args...), "--debug")...)
		outputs = append(outputs, res.stdout, res.stderr)
		if creds, err := store.Load(); err == nil {
			tokens[creds.AccessToken], tokens[creds.RefreshToken] = true, true
		}
		require.Equal(t, 0, res.code, "desklet %s: %s", strings.Join(args, " "), res.stderr)
		return res
	}
	decode := func(t *testing.T, res runResult, v any) {
		t.Helper()
		require.NoError(t, json.Unmarshal([]byte(res.stdout), v), res.stdout)
	}

	var login struct {
		Server   string `json:"server"`
		LoggedIn bool   `json:"loggedIn"`
	}
	decode(t, step(t, "login", "--no-browser"), &login)
	assert.Equal(t, srv.URL(), login.Server)
	assert.True(t, login.LoggedIn)

	var desks struct {
		Mode  string `json:"mode"`
		Desks []struct {
			ID string `json:"id"`
		} `json:"desks"`
	}
	decode(t, step(t, "desks", "--json"), &desks)
	assert.Equal(t, fakedesklet.ModeAppend, desks.Mode)
	assert.Len(t, desks.Desks, 2)

	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 64)...)
	pngPath := filepath.Join(t.TempDir(), "shot.png")
	require.NoError(t, os.WriteFile(pngPath, png, 0o600))
	var put struct {
		Items []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	decode(t, step(t, "put", pngPath), &put)
	require.Len(t, put.Items, 1)
	assert.Equal(t, "image", put.Items[0].Kind)
	imageID := put.Items[0].ID

	var ls struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	decode(t, step(t, "ls", "--json"), &ls)
	listed := make([]string, 0, len(ls.Items))
	for _, it := range ls.Items {
		listed = append(listed, it.ID)
	}
	assert.Contains(t, listed, imageID)

	getDir := t.TempDir()
	var got struct {
		SavedTo *string `json:"savedTo"`
	}
	decode(t, step(t, "get", imageID, "-o", getDir), &got)
	require.NotNil(t, got.SavedTo)
	saved, err := os.ReadFile(*got.SavedTo)
	require.NoError(t, err)
	assert.Equal(t, png, saved)

	var note struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	decode(t, step(t, "note", "--title", "t", "body"), &note)
	assert.Equal(t, "t", note.Title)
	assert.Equal(t, "body", note.Body)

	var found struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	decode(t, step(t, "search", "body"), &found)
	require.NotEmpty(t, found.Items)
	assert.Equal(t, note.ID, found.Items[0].ID)

	var tasks struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	}
	decode(t, step(t, "tasks"), &tasks)
	require.Len(t, tasks.Tasks, 1)
	assert.Equal(t, task.ID, tasks.Tasks[0].ID)

	var took struct {
		Task struct {
			State string `json:"state"`
		} `json:"task"`
	}
	decode(t, step(t, "tasks", "take", task.ID), &took)
	assert.Equal(t, "running", took.Task.State)

	var status struct {
		Status struct {
			State  string `json:"state"`
			TaskID string `json:"taskId"`
		} `json:"status"`
	}
	decode(t, step(t, "status", "working", "Summarizing", "--task", task.ID), &status)
	assert.Equal(t, task.ID, status.Status.TaskID)

	decode(t, step(t, "put", "https://example.com/summary", "--reply-to", shared.ID), &put)
	require.Len(t, put.Items, 1)
	var completed struct {
		State string `json:"state"`
	}
	decode(t, step(t, "tasks", "complete", task.ID, "--output", put.Items[0].ID), &completed)
	assert.Equal(t, "done", completed.State)
	done, ok := srv.Task(task.ID)
	require.True(t, ok)
	assert.Equal(t, []string{put.Items[0].ID}, done.Outputs)

	receiveDir := t.TempDir()
	var received struct {
		Items []struct {
			SavedTo string `json:"savedTo"`
		} `json:"items"`
	}
	decode(t, step(t, "receive", "apple", "banana", "cherry", "date", "-o", receiveDir), &received)
	require.Len(t, received.Items, 1)
	memo, err := os.ReadFile(received.Items[0].SavedTo)
	require.NoError(t, err)
	assert.Equal(t, "shared text", string(memo))

	var logout struct {
		LoggedOut bool `json:"loggedOut"`
		Revoked   bool `json:"revoked"`
	}
	decode(t, step(t, "logout"), &logout)
	assert.True(t, logout.LoggedOut)
	assert.True(t, logout.Revoked)
	assert.NotEmpty(t, srv.Revocations())
	assert.NoFileExists(t, filepath.Join(configDir, "credentials.json"))

	delete(tokens, "")
	require.NotEmpty(t, tokens)
	deviceCodes := srv.DeviceCodes()
	require.NotEmpty(t, deviceCodes)
	for _, code := range deviceCodes {
		tokens[code] = true
	}
	for _, out := range outputs {
		assert.NotContains(t, out, "X-Amz")
		for tok := range tokens {
			assert.NotContains(t, out, tok)
		}
	}
}

func TestRun_tokenRotation(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	configDir := t.TempDir()
	access, refresh := srv.IssueTokens(fakedesklet.ModeAppend)
	require.NoError(t, credentials.NewStore(configDir).Save(credentials.Credentials{
		Server: srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(-time.Minute),
	}))

	results := make([]runResult, 3)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = run(t, "--config-dir", configDir, "desks", "--json") })
	}
	wg.Wait()

	for _, res := range results {
		require.Equal(t, 0, res.code, res.stderr)
		assert.True(t, json.Valid([]byte(res.stdout)), res.stdout)
	}
	assert.Equal(t, 1, srv.RefreshGrants())
}

func TestMain_interrupt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no SIGINT delivery on windows")
	}
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	configDir := t.TempDir()
	access, refresh := srv.IssueTokens(fakedesklet.ModeRead)
	require.NoError(t, credentials.NewStore(configDir).Save(credentials.Credentials{
		Server: srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))

	var stderr bytes.Buffer
	cmd := exec.Command(buildBinary(t), "tasks", "wait", "--wait=45")
	cmd.Env = append(os.Environ(), "DESKLET_CONFIG_DIR="+configDir, "DESKLET_SERVER="+srv.URL())
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	require.Eventually(t, func() bool {
		for _, r := range srv.Requests() {
			if r.Path == fakedesklet.APIPrefix+"/tasks/wait" {
				return true
			}
		}
		return false
	}, time.Minute, 10*time.Millisecond)
	require.NoError(t, cmd.Process.Signal(os.Interrupt))

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("desklet did not exit within 5s of the interrupt")
	}
	assert.Equal(t, 130, cmd.ProcessState.ExitCode())
	assert.Contains(t, stderr.String(), "interrupted")
}

func TestCompletion_bash(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("bash completion is not used on Windows")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}

	bin := buildBinary(t)
	tests := []struct {
		name, words string
		cword       int
		want        string
	}{
		{name: "a command", words: "desklet l", cword: 1, want: "login logout ls\n"},
		{name: "a subcommand", words: "desklet host f", cword: 2, want: "folder\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			script := fmt.Sprintf(`eval "$(desklet completion bash)"; COMP_WORDS=(%s); COMP_CWORD=%d; _desklet; echo "${COMPREPLY[*]}"`,
				tc.words, tc.cword)
			cmd := exec.Command(bash, "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Equal(t, tc.want, string(out))
		})
	}
}
