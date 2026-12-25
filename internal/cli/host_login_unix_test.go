//go:build darwin || linux

package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/cli/ptytest"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestCommon_signInPlan(t *testing.T) {
	t.Parallel()
	const token = "ft-first-half-second-half"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(upstream.Close)
	spec := planRuntime(t, upstream.URL)

	tests := []struct {
		name   string
		pastes []string
		asks   string
	}{
		{name: "a token copied across two lines", pastes: []string{" ft-first-half-\n  second-half\n"}},
		{name: "an API key", pastes: []string{"fk-api-key\n", token + "\n"}, asks: "This is not the whole token. It starts with ft-"},
		{name: "a token the vendor refuses", pastes: []string{"ft-first-half-\n", token + "\n"}, asks: "refused the key (401)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keyboard, tty := ptytest.Open(t)
			out := &lockedBuffer{}
			c, env := hostCommon(t, nil)
			c.Stdin, c.Stderr = tty, out

			done := make(chan error, 1)
			go func() { done <- c.signInPlan(env.dir, spec) }()
			for i, paste := range tc.pastes {
				require.Eventually(t, func() bool { return strings.Count(out.String(), "Paste the token") == i+1 },
					time.Minute, 5*time.Millisecond, "each wrong paste asks once more")
				_, err := keyboard.WriteString(paste)
				require.NoError(t, err)
			}
			require.NoError(t, <-done)

			stored, _, err := env.dir.LoadKey("fakert")
			require.NoError(t, err)
			assert.Equal(t, hoststate.Key{Kind: "oauth_token", Value: token, SavedAt: stored.SavedAt}, stored)
			assert.Contains(t, out.String(), tc.asks)
			assert.NotContains(t, out.String(), "half", "the token is never printed")
			_, err = os.Stat(env.dir.RuntimesChanged())
			require.NoError(t, err, "the running host is told to detect again")

			_, err = keyboard.WriteString("yes\n")
			require.NoError(t, err)
			assert.NoError(t, c.confirm(confirmation{text: "Next?", refused: "refused", action: "go on"}),
				"nothing of the token is left for the next prompt")
		})
	}
}

func TestSetupCommand_Execute_signIn(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") == "fk-refused" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(upstream.Close)
	plan := planRuntime(t, upstream.URL)
	plan.Plan.Name, plan.KeyName = "My fake plan", "a fake API key"
	key := protectedRuntime(t, upstream.URL)
	key.KeyName = "a fake API key"

	tests := []struct {
		name  string
		spec  runtimes.Spec
		steps [][2]string
		want  string
		saved string
	}{
		{name: "a plan", spec: plan, want: "  1  My fake plan\n  2  A fake API key\n", saved: "ft-plan-token",
			steps: [][2]string{{"Type a number, 1 to 2: ", "1\n"}, {"Paste the token", "ft-plan-token\n"}}},
		{name: "a refused key, then a good one", spec: key, want: "Not signed in to Fake runtime:", saved: "fk-good",
			steps: [][2]string{{"(it is not shown): ", "fk-refused\n"}, {"Press Enter to try again", "\n"},
				{"(it is not shown): ", "fk-good\n"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keyboard, tty := ptytest.Open(t)
			out := &lockedBuffer{}
			c, env, _ := setupCommon(t, fakedesklet.New(t, fakedesklet.Opts{}), tc.spec)
			c.Stdin, c.Stderr = tty, out

			done := make(chan error, 1)
			go func() { done <- runCmd(c, &SetupCommand{Args: SetupArgs{Program: "fakert"}}) }()
			asked := map[string]int{}
			for _, step := range tc.steps {
				asked[step[0]]++
				require.Eventually(t, func() bool { return strings.Count(out.String(), step[0]) == asked[step[0]] },
					time.Minute, 5*time.Millisecond)
				_, err := keyboard.WriteString(step[1])
				require.NoError(t, err)
			}
			require.NoError(t, <-done)

			assert.Contains(t, out.String(), tc.want)
			assert.NotContains(t, out.String(), tc.saved, "what was pasted is never printed")
			stored, _, err := env.dir.LoadKey("fakert")
			require.NoError(t, err)
			assert.Equal(t, tc.saved, stored.Value, "a protected program is ready with what was pasted")
		})
	}
}
