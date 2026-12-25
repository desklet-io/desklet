package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func TestMain(m *testing.M) {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "fakert" {
		// syscall.Exit skips the race runtime's exit sleep in the fake program
		syscall.Exit(fakeRuntimeMain(os.Args[1:]))
	}
	// without this a sandbox probe of the test binary would run the whole suite again
	if len(os.Args) > 2 && os.Args[1] == "host" && strings.HasPrefix(os.Args[2], "sandbox-") {
		os.Exit(Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, "test"))
	}
	os.Exit(m.Run())
}

func fakeRuntimeMain(args []string) int {
	switch {
	case slices.Equal(args, []string{"--version"}):
		fmt.Println("fakert 1.2.3")
		return 0
	case len(args) > 0 && args[0] == "login":
		fmt.Println("login args:", strings.Join(args[1:], " "))
		if slices.Contains(args, "--fail") {
			return 3
		}
		if err := os.WriteFile(filepath.Join(os.Getenv("FAKERT_HOME"), "signed-in"), nil, 0o600); err != nil {
			return 1
		}
		return 0
	}
	if slices.Equal(args, []string{"setup-token"}) {
		return 0
	}
	return 2
}

func fakeRuntime(t *testing.T) runtimes.Spec {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)

	program := filepath.Join(t.TempDir(), "fakert")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	if err := os.Link(self, program); err != nil {
		data, err := os.ReadFile(self)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(program, data, 0o700))
	}

	return runtimes.Spec{
		ID: "fakert", Name: "Fake runtime", Program: program, VersionArgs: []string{"--version"},
		NativeArgs: []string{}, HomeEnv: "FAKERT_HOME", LoginArgs: []string{"login"},
		SignedIn: func(_ context.Context, _ runtimes.Run, home string) bool {
			_, err := os.Stat(filepath.Join(home, "signed-in"))
			return err == nil
		},
	}
}

func TestHostLoginCommand_Execute(t *testing.T) {
	t.Parallel()
	spec := fakeRuntime(t)
	protected := protectedRuntime(t, "http://127.0.0.1:1")

	tests := []struct {
		name      string
		json      bool
		protected bool
		chatgpt   bool
		args      []string
		signedIn  bool
		out       string
	}{
		{name: "human", args: []string{"--console"}, signedIn: true, out: "Signed in to Fake runtime.\n"},
		{name: "json", json: true, signedIn: true, out: `{"schemaVersion":1,"runtime":"fakert","signedIn":true}`},
		{name: "login failed", args: []string{"--fail"},
			out: "Not signed in to Fake runtime; run `desklet host login fakert` again.\n"},
		{name: "a protected program points to its key", protected: true, signedIn: true,
			out: "Signed in to Fake runtime. Protected runs on this computer do not use this sign-in; " +
				"they use the model key from `desklet host login fakert --key`.\n"},
		{name: "a ChatGPT sign-in names the plan protected runs use", protected: true, chatgpt: true, signedIn: true,
			out: "Signed in to Fake runtime with your ChatGPT Plus plan; protected runs use it.\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := hostCommon(t, nil)
			c.seams.specs, c.JSON = []runtimes.Spec{spec}, tc.json
			if tc.protected {
				c.seams.specs = []runtimes.Spec{protected}
				c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"})
			}
			if tc.chatgpt {
				c.seams.specs[0].ChatGPT = signInChatGPT(t, env.dir, "fakert")
			}

			args := append([]string{"host", "--host-dir", env.dir.Root(), "login", "fakert", "--"}, tc.args...)
			require.Equal(t, 0, run(&c, args), stderr(c))

			if tc.json {
				assert.JSONEq(t, tc.out, stdout(c))
			} else {
				assert.Equal(t, tc.out, stdout(c))
			}
			assert.Contains(t, stderr(c), "login args: "+strings.Join(tc.args, " "), "the program's own output goes to stderr")
			_, err := os.Stat(env.dir.RuntimesChanged())
			assert.NoError(t, err, "the running host is told to detect again")

			home, err := env.dir.RuntimeHome("fakert")
			require.NoError(t, err)
			_, err = os.Stat(filepath.Join(home, "signed-in"))
			assert.Equal(t, tc.signedIn, err == nil, "the login runs with the isolated config home")
		})
	}
}

func TestHostLoginCommand_Execute_unknown(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	c.seams.specs = []runtimes.Spec{fakeRuntime(t)}

	code := run(&c, []string{"host", "--host-dir", env.dir.Root(), "login", "cursor"})

	assert.Equal(t, 2, code)
	assert.Contains(t, stderr(c), `invalid program "cursor": use fakert`)
	assert.Empty(t, stdout(c))
}

func TestHostLoginCommand_Execute_keyNoCredits(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/responses" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type": "insufficient_quota"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(upstream.Close)
	spec := protectedRuntime(t, upstream.URL)
	spec.Vendor.Credits = gateway.Credits{Path: "/v1/responses", Body: `{}`, Empty: `"insufficient_quota"`}
	spec.BillingPage = "https://billing.example"

	c, env := hostCommon(t, nil)
	c.seams.specs, c.Stdin = []runtimes.Spec{spec}, strings.NewReader("fk-empty\n")

	require.NoError(t, runCmd(c, &HostLoginCommand{Args: HostLoginArgs{Runtime: "fakert"}, Key: true}))

	stored, _, err := env.dir.LoadKey("fakert")
	require.NoError(t, err)
	assert.Equal(t, "fk-empty", stored.Value, "the key is stored anyway, so adding credits is the only step left")
	assert.Equal(t, "Stored the Fake runtime API key on this computer; protected runs use it.\n\n"+
		"The key's account has no credits left, so Fake runtime cannot work yet.\n"+
		"Open https://billing.example in your browser.\n\n  Add credits there, then retry the task.\n", stdout(c))
}

func TestHostLoginCommand_Execute_keyPage(t *testing.T) {
	t.Parallel()
	spec := protectedRuntime(t, "http://127.0.0.1:1")
	spec.KeyText, spec.KeyPage = "a fake key", "https://keys.example/new"

	c, _ := hostCommon(t, nil)
	var opened []string
	c.seams.specs, c.seams.terminal = []runtimes.Spec{spec}, func() bool { return true }
	c.seams.openURL = func(u string) error {
		opened = append(opened, u)
		return nil
	}

	err := runCmd(c, &HostLoginCommand{Args: HostLoginArgs{Runtime: "fakert"}, Key: true})

	require.Error(t, err, "the test has no terminal to read the key from")
	assert.Equal(t, []string{"https://keys.example/new"}, opened, "the key page opens before the prompt waits")
	assert.Contains(t, stderr(c), "Protected runs of Fake runtime need a fake key.\n"+
		"Opening https://keys.example/new in your browser.\n\n  Create a key there and copy it.\n\nPaste the Fake runtime key")
}

func TestHostLoginCommand_Execute_key(t *testing.T) {
	t.Parallel()
	const key = "fk-secret-123"
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(upstream.Close)
	spec := protectedRuntime(t, upstream.URL)

	tests := []struct {
		name  string
		input string
		json  bool
		call  bool
		out   string
		err   string
	}{
		{name: "a bad format", input: "sk-ant-api03-x\n", err: "this is not a Fake runtime key: a Fake runtime key starts with fk-"},
		{name: "refused by the vendor", input: "fk-wrong\n", call: true, err: "refused the key (401)"},
		{name: "no key", input: "\n", err: "no key: pass it on stdin"},
		{name: "stored", input: key + "\n", call: true,
			out: "Stored the Fake runtime API key on this computer; protected runs use it.\n"},
		{name: "stored, json", input: key, json: true, call: true, out: `{"schemaVersion":1,"runtime":"fakert","key":"api_key"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls.Store(0)
			c, env := hostCommon(t, nil)
			c.seams.specs, c.JSON, c.Stdin = []runtimes.Spec{spec}, tc.json, strings.NewReader(tc.input)

			err := runCmd(c, &HostLoginCommand{Args: HostLoginArgs{Runtime: "fakert"}, Key: true})
			assert.Equal(t, tc.call, calls.Load() == 1, "one test call, only for a well-formed key")
			assert.NotContains(t, stdout(c)+stderr(c), "fk-wrong")
			assert.NotContains(t, stdout(c)+stderr(c), key, "the key is never printed")
			stored, _, lerr := env.dir.LoadKey("fakert")
			require.NoError(t, lerr)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				assert.NotContains(t, err.Error(), "fk-wrong")
				assert.Empty(t, stored.Value, "nothing is stored")
				return
			}

			require.NoError(t, err)
			if tc.json {
				assert.JSONEq(t, tc.out, stdout(c))
			} else {
				assert.Equal(t, tc.out, stdout(c))
			}
			assert.Equal(t, hoststate.Key{Kind: "api_key", Value: key, SavedAt: stored.SavedAt}, stored)
			_, err = os.Stat(env.dir.RuntimesChanged())
			assert.NoError(t, err, "the running host is told to detect again")

			c.Stdout = &bytes.Buffer{}
			require.NoError(t, runCmd(c, &HostLoginCommand{Args: HostLoginArgs{Runtime: "fakert"}, Remove: true}))
			_, ok, err := env.dir.LoadKey("fakert")
			require.NoError(t, err)
			assert.False(t, ok, "--remove deletes the key")
		})
	}
}

func planRuntime(t *testing.T, upstream string) runtimes.Spec {
	t.Helper()
	spec := protectedRuntime(t, upstream)
	spec.Plan = &runtimes.PlanLogin{Args: []string{"setup-token"}, Key: gateway.KeyOAuth, Text: "If the terms allow it."}
	spec.Vendor.KeyHeaders[gateway.KeyOAuth] = "Authorization"
	spec.KeyEnv[gateway.KeyOAuth], spec.KeyPrefixes[gateway.KeyOAuth] = "FAKERT_TOKEN", "ft-"
	return spec
}

func TestCommon_signInPlan_noTerminal(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	c.Stdin = strings.NewReader("ft-token\n")

	require.ErrorContains(t, c.signInPlan(env.dir, planRuntime(t, "http://127.0.0.1:1")), "no terminal")

	_, stored, err := env.dir.LoadKey("fakert")
	require.NoError(t, err)
	assert.False(t, stored)
}

func signInChatGPT(t *testing.T, dir *hoststate.Dir, id string) *runtimes.ChatGPT {
	t.Helper()
	home, err := dir.RuntimeHome(id)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(home, 0o700))

	claims, err := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{
		"chatgpt_plan_type": "plus", "chatgpt_account_id": "acc",
	}})
	require.NoError(t, err)
	tokens, err := json.Marshal(map[string]any{"tokens": hoststate.ChatGPTTokens{
		IDToken: "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig", AccessToken: "access",
		RefreshToken: "refresh", AccountID: "acc",
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(home, "auth.json"), tokens, 0o600))

	return &runtimes.ChatGPT{Upstream: "https://chat.example.com", TokenURL: "https://auth.example.com/oauth/token"}
}
