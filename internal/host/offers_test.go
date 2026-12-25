package host

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

type silentAPI struct {
	runAPI
	t *testing.T
}

func (a silentAPI) RunState(context.Context, string, hostapi.RunStateReq) (string, error) {
	a.t.Error("the offer read posted a run state")
	return "", nil
}

func (a silentAPI) Events(context.Context, string, []hostapi.Event) (hostapi.EventsResult, error) {
	a.t.Error("the offer read posted events")
	return hostapi.EventsResult{}, nil
}

func TestRunner_readModels(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a read-only folder does not stop writes here")
	}

	tests := []struct {
		name        string
		flags       []string
		bound       time.Duration
		wantModels  []runtimes.Model
		wantEfforts []runtimes.Choice
		wantDefault string
		wantErr     bool
	}{
		{name: "the lists without the default entry", bound: 10 * time.Second,
			wantModels: []runtimes.Model{
				{Value: "fast", Name: "Fast", Efforts: []runtimes.Choice{{Value: "low", Name: "Low"}}},
				{Value: "smart", Name: "Smart", Efforts: []runtimes.Choice{{Value: "low", Name: "Low"}, {Value: "high", Name: "High"}}},
			},
			wantEfforts: []runtimes.Choice{{Value: "low", Name: "Low"}}, wantDefault: "Fast"},
		{name: "a program that never answers", flags: []string{"--sleep"}, bound: 300 * time.Millisecond, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.opts.API = silentAPI{t: t}
			runs := filepath.Join(h.dir.Root(), "runs")
			require.NoError(t, os.Chmod(runs, 0o500))
			t.Cleanup(func() { _ = os.Chmod(runs, 0o700) })

			r, err := newOfferRunner(h.opts, h.runtime(t, tt.flags...), false, "")
			require.NoError(t, err)
			began := time.Now()
			offer, err := r.readModels(t.Context(), tt.bound)

			if tt.wantErr {
				require.Error(t, err)
				assert.Less(t, time.Since(began), tt.bound+exitWait+stopGrace, "the read ends within its bound")
			} else {
				require.NoError(t, err, "an offer read saves no run record, so a read-only runs folder does not stop it")
				assert.Equal(t, tt.wantModels, offer.Models)
				assert.Equal(t, tt.wantEfforts, offer.DefaultEfforts)
				assert.Equal(t, tt.wantDefault, offer.DefaultModel, "the pickers name what Default stands for")
			}
			select {
			case <-r.exited:
			default:
				t.Fatal("the program is still running after the read")
			}
			assert.NoDirExists(t, r.folder.Path, "the offer folder is removed")
			assert.Equal(t, filepath.Join(h.dir.Root(), "tmp", ".offers", "fake", "work"), r.folder.Path)
			assert.FileExists(t, filepath.Join(h.dir.Root(), "logs", "offers", "fake.log"))
			entries, err := os.ReadDir(runs)
			require.NoError(t, err)
			assert.Empty(t, entries, "an offer read leaves nothing under runs")
		})
	}
}

func TestOfferWays(t *testing.T) {
	t.Parallel()

	allowed := time.Now()
	plain := runtimes.Spec{ID: "fake"}
	guarded := runtimes.Spec{ID: "codex", Vendor: &gateway.Vendor{}, ChatGPT: &runtimes.ChatGPT{},
		KeyEnv: map[gateway.KeyKind]string{gateway.KeyAPI: "K", gateway.KeyChatGPT: "K"},
		Home:   runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}}
	on := Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	off := Evaluation{State: hoststate.ProtectionOff, Mechanism: protectionNone}

	tests := []struct {
		name       string
		d          runtimes.Detected
		signIn     bool
		eval       Evaluation
		allowed    *time.Time
		fullAccess *time.Time
		want       []runtimes.Payment
	}{
		{name: "unprotected, allowed and signed in", d: runtimes.Detected{Spec: plain, Launch: []string{"x"}, SignedIn: true},
			eval: off, allowed: &allowed, want: []runtimes.Payment{""}},
		{name: "unprotected, not allowed", d: runtimes.Detected{Spec: plain, Launch: []string{"x"}, SignedIn: true}, eval: off},
		{name: "unprotected, signed out", d: runtimes.Detected{Spec: plain, Launch: []string{"x"}}, eval: off, allowed: &allowed},
		{name: "protected with a stored key", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"}, Key: gateway.KeyAPI},
			eval: on, want: []runtimes.Payment{runtimes.PaymentKey}},
		{name: "protected with only a sign-in", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"}, SignedIn: true},
			signIn: true, eval: on, want: []runtimes.Payment{runtimes.PaymentChatGPT}},
		{name: "protected with both, each read on its own", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"},
			Key: gateway.KeyAPI}, signIn: true, eval: on,
			want: []runtimes.Payment{runtimes.PaymentChatGPT, runtimes.PaymentKey}},
		{name: "protected with neither", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"}, SignedIn: true},
			eval: on, allowed: &allowed},
		{name: "full access beside the protected ways", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"},
			Key: gateway.KeyAPI, SignedIn: true}, eval: on, fullAccess: &allowed,
			want: []runtimes.Payment{runtimes.PaymentKey, runtimes.OfferFullAccess}},
		{name: "full access, signed out", d: runtimes.Detected{Spec: guarded, Launch: []string{"x"}, Key: gateway.KeyAPI},
			eval: on, fullAccess: &allowed, want: []runtimes.Payment{runtimes.PaymentKey}},
		{name: "unprotected, only full access allowed", d: runtimes.Detected{Spec: plain, Launch: []string{"x"}, SignedIn: true},
			eval: off, fullAccess: &allowed, want: []runtimes.Payment{""}},
		{name: "not runnable", d: runtimes.Detected{Spec: plain, Launch: []string{"x"}, SignedIn: true, Problem: "too old"},
			eval: off, allowed: &allowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			state := ""
			if tt.signIn {
				state = "ok"
			}
			tt.d.ChatGPT = testSignIn(t, dir, state)

			cfg := hoststate.Config{UnprotectedAllowedAt: tt.allowed, FullAccessAllowedAt: tt.fullAccess}
			assert.Equal(t, tt.want, offerWays(tt.d, tt.eval, cfg))
		})
	}
}
