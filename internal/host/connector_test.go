package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func TestBuildState_offers(t *testing.T) {
	t.Parallel()

	d := runtimes.Detected{Spec: runtimes.Spec{ID: "fake", Name: "Fake"}, Version: "1.0", Launch: []string{"x"}, SignedIn: true}
	eval := Evaluation{State: hoststate.ProtectionOff, Mechanism: protectionNone}
	fp := d.Fingerprint("", "0.9.0", eval.RuntimeProtection(d.Spec))
	listed := []runtimes.Model{{Value: "smart", Name: "Smart", Efforts: []runtimes.Choice{{Value: "high", Name: "High"}}}}

	tests := []struct {
		name        string
		offer       *runtimes.Offer
		wantModels  []hostapi.Model
		wantEfforts []hostapi.Choice
		wantDefault string
	}{
		{name: "a matching offer", offer: &runtimes.Offer{Fingerprint: fp, Models: listed,
			DefaultEfforts: []runtimes.Choice{{Value: "low", Name: "Low"}}, DefaultModel: "Opus 5.5"},
			wantDefault: "Opus 5.5",
			wantModels:  []hostapi.Model{{Value: "smart", Name: "Smart", Efforts: []hostapi.Choice{{Value: "high", Name: "High"}}}},
			wantEfforts: []hostapi.Choice{{Value: "low", Name: "Low"}}},
		{name: "a program with no choice", offer: &runtimes.Offer{Fingerprint: fp},
			wantModels: []hostapi.Model{}, wantEfforts: []hostapi.Choice{}},
		{name: "a stale offer", offer: &runtimes.Offer{Fingerprint: "old", Models: listed}},
		{name: "a failed read", offer: &runtimes.Offer{Fingerprint: fp, Failed: true, At: time.Now()}},
		{name: "never read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			if tt.offer != nil {
				require.NoError(t, runtimes.SaveOffer(dir, "fake", "", *tt.offer))
			}

			detected := []runtimes.Detected{d}
			rts := runtimeReport(detected, eval, false)
			offers := matchingOffers(dir, slog.New(slog.DiscardHandler), detected, eval, "0.9.0")
			st := buildState(hoststate.Config{}, rts, offers, eval, "", "", "0.9.0", 1, nil)

			require.Len(t, st.Runtimes, 1)
			assert.Equal(t, tt.wantModels, st.Runtimes[0].Models)
			assert.Equal(t, tt.wantEfforts, st.Runtimes[0].DefaultEfforts)
			assert.Equal(t, tt.wantDefault, st.Runtimes[0].DefaultModel)
			assert.Nil(t, rts[0].Models, "the lists stay out of the plain report setRuntimes compares")
		})
	}
}

func TestBuildState_payments(t *testing.T) {
	t.Parallel()

	codex := runtimes.Spec{ID: "codex", Name: "Codex", Vendor: &gateway.Vendor{}, ChatGPT: &runtimes.ChatGPT{},
		KeyEnv: map[gateway.KeyKind]string{gateway.KeyAPI: "K", gateway.KeyChatGPT: "K"},
		Home:   runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}}
	claude := codex
	claude.ID, claude.ChatGPT, claude.KeyEnv = "claude", nil, map[gateway.KeyKind]string{gateway.KeyAPI: "K"}
	eval := Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	planModels := []hostapi.Model{{Value: "gpt-6-sol", Name: "Sol", Efforts: []hostapi.Choice{}}}
	keyModels := []hostapi.Model{{Value: "gpt-5.5", Name: "5.5", Efforts: []hostapi.Choice{}}}

	tests := []struct {
		name         string
		spec         runtimes.Spec
		signIn       string
		key          bool
		wantSignedIn bool
		wantPayments []hostapi.Payment
		wantModels   []hostapi.Model
	}{
		{name: "both ways: the plan is the default", spec: codex, signIn: "ok", key: true, wantSignedIn: true,
			wantPayments: []hostapi.Payment{
				{Kind: "chatgpt", Ready: true, Models: planModels, DefaultEfforts: []hostapi.Choice{}},
				{Kind: "key", Ready: true, Models: keyModels, DefaultEfforts: []hostapi.Choice{}},
			}, wantModels: planModels},
		{name: "only a sign-in is signed in", spec: codex, signIn: "ok", wantSignedIn: true,
			wantPayments: []hostapi.Payment{
				{Kind: "chatgpt", Ready: true, Models: planModels, DefaultEfforts: []hostapi.Choice{}},
				{Kind: "key", Models: []hostapi.Model{}, DefaultEfforts: []hostapi.Choice{}},
			}, wantModels: planModels},
		{name: "only a key", spec: codex, key: true, wantSignedIn: true,
			wantPayments: []hostapi.Payment{
				{Kind: "chatgpt", Models: []hostapi.Model{}, DefaultEfforts: []hostapi.Choice{}},
				{Kind: "key", Ready: true, Models: keyModels, DefaultEfforts: []hostapi.Choice{}},
			}, wantModels: keyModels},
		{name: "a refused sign-in is not ready", spec: codex, signIn: "refused", key: true, wantSignedIn: true,
			wantPayments: []hostapi.Payment{
				{Kind: "chatgpt", Models: []hostapi.Model{}, DefaultEfforts: []hostapi.Choice{}},
				{Kind: "key", Ready: true, Models: keyModels, DefaultEfforts: []hostapi.Choice{}},
			}, wantModels: keyModels},
		{name: "no way", spec: codex,
			wantPayments: []hostapi.Payment{
				{Kind: "chatgpt", Models: []hostapi.Model{}, DefaultEfforts: []hostapi.Choice{}},
				{Kind: "key", Models: []hostapi.Model{}, DefaultEfforts: []hostapi.Choice{}},
			}},
		{name: "a program with one way sends no payments", spec: claude, key: true, wantSignedIn: true,
			wantModels: keyModels},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			d := runtimes.Detected{Spec: tt.spec, Version: "0.172.0", Launch: []string{"x"}}
			if tt.key {
				d.Key = gateway.KeyAPI
			}
			if tt.spec.ChatGPT != nil {
				d.ChatGPT = testSignIn(t, dir, tt.signIn)
			}

			for way, models := range map[runtimes.Payment][]runtimes.Model{
				runtimes.PaymentChatGPT: {{Value: "gpt-6-sol", Name: "Sol"}}, runtimes.PaymentKey: {{Value: "gpt-5.5", Name: "5.5"}},
			} {
				fp := d.Fingerprint(way, "0.9.0", "seatbelt")
				require.NoError(t, runtimes.SaveOffer(dir, tt.spec.ID, way, runtimes.Offer{Fingerprint: fp, Models: models}))
			}

			detected := []runtimes.Detected{d}
			rts := runtimeReport(detected, eval, false)
			offers := matchingOffers(dir, slog.New(slog.DiscardHandler), detected, eval, "0.9.0")
			st := buildState(hoststate.Config{}, rts, offers, eval, "", "", "0.9.0", 1, nil)

			require.Len(t, st.Runtimes, 1)
			assert.Equal(t, tt.wantSignedIn, st.Runtimes[0].SignedIn)
			assert.Equal(t, tt.wantPayments, st.Runtimes[0].Payments)
			assert.Equal(t, tt.wantModels, st.Runtimes[0].Models)
			for _, p := range rts[0].Payments {
				assert.Nil(t, p.Models, "the lists stay out of the plain report setRuntimes compares")
			}
		})
	}
}

func TestBuildState_fullAccess(t *testing.T) {
	t.Parallel()

	spec := runtimes.Spec{ID: "claude", Name: "Claude", Vendor: &gateway.Vendor{},
		KeyEnv: map[gateway.KeyKind]string{gateway.KeyAPI: "K"},
		Home:   runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}}
	on := Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	off := Evaluation{State: hoststate.ProtectionOff, Mechanism: protectionNone}
	model := func(v string) []hostapi.Model {
		return []hostapi.Model{{Value: v, Name: v, Efforts: []hostapi.Choice{}}}
	}
	unlisted := func(allowed, signedIn bool) *hostapi.FullAccess {
		return &hostapi.FullAccess{Allowed: allowed, SignedIn: signedIn, Models: []hostapi.Model{},
			DefaultEfforts: []hostapi.Choice{}}
	}

	tests := []struct {
		name       string
		eval       Evaluation
		allowed    bool
		signedIn   bool
		wantModels []hostapi.Model
		want       *hostapi.FullAccess
	}{
		{name: "both lists side by side", eval: on, allowed: true, signedIn: true, wantModels: model("by-key"),
			want: &hostapi.FullAccess{Allowed: true, SignedIn: true, Models: model("by-sign-in"),
				DefaultEfforts: []hostapi.Choice{}}},
		{name: "a yes taken back lists nothing", eval: on, signedIn: true, wantModels: model("by-key"),
			want: unlisted(false, true)},
		{name: "a stored key is not the program's sign-in", eval: on, allowed: true, wantModels: model("by-key"),
			want: unlisted(true, false)},
		{name: "absent without protection", eval: off, allowed: true, signedIn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			d := runtimes.Detected{Spec: spec, Version: "2.1.0", Launch: []string{"x"}, Key: gateway.KeyAPI, SignedIn: tt.signedIn}
			for way, value := range map[runtimes.Payment]string{
				runtimes.PaymentKey: "by-key", runtimes.OfferFullAccess: "by-sign-in",
			} {
				require.NoError(t, runtimes.SaveOffer(dir, spec.ID, way, runtimes.Offer{
					Fingerprint: d.Fingerprint(way, "0.9.0", wayProtection(d, on, way)),
					Models:      []runtimes.Model{{Value: value, Name: value}},
				}))
			}

			detected := []runtimes.Detected{d}
			rts := runtimeReport(detected, tt.eval, tt.allowed)
			offers := matchingOffers(dir, slog.New(slog.DiscardHandler), detected, tt.eval, "0.9.0")
			st := buildState(hoststate.Config{}, rts, offers, tt.eval, "", "", "0.9.0", 1, nil)

			require.Len(t, st.Runtimes, 1)
			assert.Equal(t, tt.wantModels, st.Runtimes[0].Models)
			assert.Equal(t, tt.want, st.Runtimes[0].FullAccess)
			if tt.want != nil {
				assert.Nil(t, rts[0].FullAccess.Models, "the lists stay out of the plain report setRuntimes compares")
			}
		})
	}
}

// testSignIn writes a Codex sign-in; "refused" has its refresh refused, "" writes none
func testSignIn(t *testing.T, dir *hoststate.Dir, state string) *runtimes.ChatGPTSource {
	t.Helper()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(refusing.Close)
	s := runtimes.NewChatGPTSource(runtimes.ChatGPTSourceOpts{
		Dir: dir, Runtime: "codex", ChatGPT: &runtimes.ChatGPT{TokenURL: refusing.URL}, HTTP: refusing.Client(),
	})
	if state == "" {
		return s
	}

	access := "e30.eyJleHAiOjQxMDI0NDQ4MDB9.sig"
	if state == "refused" {
		access = "e30.eyJleHAiOjF9.sig"
	}
	idToken := "e30.eyJodHRwczovL2FwaS5vcGVuYWkuY29tL2F1dGgiOnsiY2hhdGdwdF9hY2NvdW50X2lkIjoiYWNjIn19.sig"
	auth := `{"auth_mode":"chatgpt","tokens":{"id_token":"` + idToken + `","access_token":"` + access +
		`","refresh_token":"r1","account_id":"acc"}}`
	path := filepath.Join(dir.Root(), "runtimes", "codex", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(auth), 0o600))

	if state == "refused" {
		_, err := s.Token(t.Context())
		require.ErrorIs(t, err, runtimes.ErrSignInRefused)
	}
	return s
}

func TestReportModels(t *testing.T) {
	t.Parallel()

	efforts := make([]runtimes.Choice, 0, 12)
	for i := range 12 {
		v := string(rune('a' + i))
		efforts = append(efforts, runtimes.Choice{Value: v, Name: v})
	}
	models := make([]runtimes.Model, 0, 38)
	models = append(models,
		runtimes.Model{Value: "dup", Name: "First", Efforts: append([]runtimes.Choice{{Value: "a", Name: "Again"}}, efforts...)},
		runtimes.Model{Value: "dup", Name: "Second"},
		runtimes.Model{Value: strings.Repeat("v", maxChoiceValue+1), Name: "Long value"},
		runtimes.Model{Value: "long-name", Name: strings.Repeat("n", maxChoiceName+1)},
		runtimes.Model{Value: "ctl\n", Name: "Control"},
		runtimes.Model{Value: "tab", Name: "Ta\tb"},
		runtimes.Model{Value: "empty-name", Name: ""},
		runtimes.Model{Value: "price-€", Name: strings.Repeat("€", maxChoiceName)},
	)
	for i := range 30 {
		models = append(models, runtimes.Model{Value: strings.Repeat("m", i+1), Name: "M"})
	}

	got := reportModels(models)
	require.Len(t, got, maxReportModels)
	assert.Equal(t, "First", got[0].Name, "the first of repeated values wins")
	assert.Equal(t, "price-€", got[1].Value, "a limit counts characters, not bytes")
	assert.Equal(t, strings.Repeat("m", maxReportModels-2), got[maxReportModels-1].Value)

	require.Len(t, got[0].Efforts, maxReportEfforts)
	assert.Equal(t, hostapi.Choice{Value: "a", Name: "Again"}, got[0].Efforts[0])
	assert.Equal(t, "b", got[0].Efforts[1].Value)
	assert.Equal(t, []hostapi.Choice{}, got[1].Efforts, "no levels is an empty list, not a missing one")
}

type syncAPI struct {
	connectorAPI

	mu    sync.Mutex
	syncs int
	cmds  []hostapi.Command
	acks  [][]hostapi.Ack
	ack   func(seqs []int64) error
}

func (a *syncAPI) Sync(context.Context, int64, time.Duration) (hostapi.SyncResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncs++
	if a.syncs > 1 || len(a.cmds) == 0 {
		return hostapi.SyncResult{}, nil
	}
	return hostapi.SyncResult{Commands: a.cmds, Cursor: a.cmds[len(a.cmds)-1].Seq}, nil
}

func (a *syncAPI) Ack(_ context.Context, acks []hostapi.Ack) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acks = append(a.acks, acks)
	return a.ack(ackSeqs(acks))
}

func applied(seqs ...int64) []hostapi.Ack {
	acks := make([]hostapi.Ack, 0, len(seqs))
	for _, seq := range seqs {
		acks = append(acks, hostapi.Ack{Seq: seq, Result: hostapi.AckApplied})
	}
	return acks
}

func ackSeqs(acks []hostapi.Ack) []int64 {
	seqs := make([]int64, 0, len(acks))
	for _, a := range acks {
		seqs = append(seqs, a.Seq)
	}
	return seqs
}

func newSyncConnector(t *testing.T, api *syncAPI) *connector {
	t.Helper()
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	return &connector{api: api, sup: &Supervisor{sync: &syncStore{dir: dir}}, dir: dir,
		log: slog.New(slog.DiscardHandler), status: func(func(*hoststate.Status)) {},
		backoff: time.Millisecond, minPoll: 10 * time.Millisecond}
}

func TestConnector_setServer(t *testing.T) {
	known := hostapi.ServerFeatures
	t.Cleanup(func() { hostapi.ServerFeatures = known })
	hostapi.ServerFeatures = []string{"head"}

	tests := []struct {
		name   string
		server hostapi.Server
		has    bool
		warns  int
	}{
		{name: "a server with every feature", server: hostapi.Server{Protocol: hostapi.Protocol, Features: []string{"head"}},
			has: true},
		{name: "a server without a feature warns once", server: hostapi.Server{Protocol: hostapi.Protocol}, warns: 1},
		{name: "another protocol warns once", server: hostapi.Server{Protocol: 2, Features: []string{"head"}}, has: true,
			warns: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			c := &connector{log: slog.New(slog.NewTextHandler(&logs, nil))}

			c.setServer(tc.server)
			c.setServer(tc.server)

			assert.Equal(t, tc.has, c.serverHas("head"))
			assert.Equal(t, tc.warns, strings.Count(logs.String(), "level=WARN"))
		})
	}
}

func TestConnector_syncLoop(t *testing.T) {
	t.Parallel()

	api := &syncAPI{}
	c := newSyncConnector(t, api)
	c.minPoll = 100 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	require.ErrorIs(t, c.syncLoop(ctx), context.DeadlineExceeded)
	most := int(time.Since(started)/c.minPoll) + 1

	api.mu.Lock()
	defer api.mu.Unlock()
	assert.LessOrEqual(t, api.syncs, most, "a server that answers at once is not polled in a tight loop")
}

func TestAdvanceCursor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		res     hostapi.SyncResult
		seqs    []int64
		useHead bool
		cursor  int64
		pending []int64
	}{
		{name: "a batch moves the cursor to its last command",
			res: hostapi.SyncResult{Cursor: 12, Head: 12}, seqs: []int64{11, 12}, useHead: true, cursor: 12,
			pending: []int64{9, 11, 12}},
		{name: "a command inserted during the poll is not skipped",
			res: hostapi.SyncResult{Cursor: 11, Head: 14}, seqs: []int64{11}, useHead: true, cursor: 11,
			pending: []int64{9, 11}},
		{name: "an empty answer keeps the cursor",
			res: hostapi.SyncResult{Cursor: 10, Head: 10}, useHead: true, cursor: 10, pending: []int64{9}},
		{name: "a restored server starts the cursor over, so commands made since the restore arrive",
			res: hostapi.SyncResult{Cursor: 10, Head: 6}, useHead: true, cursor: 0},
		{name: "a server without head never moves the cursor back",
			res: hostapi.SyncResult{Cursor: 10}, cursor: 10, pending: []int64{9}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := hoststate.Sync{Cursor: 10, PendingAcks: applied(9)}

			advanceCursor(&s, 10, tc.res, applied(tc.seqs...), tc.useHead)

			assert.Equal(t, tc.cursor, s.Cursor)
			assert.ElementsMatch(t, tc.pending, ackSeqs(s.PendingAcks))
		})
	}
}

func TestConnector_ack(t *testing.T) {
	t.Parallel()

	seqs := make([]int64, hostapi.MaxAcks+20)
	for i := range seqs {
		seqs[i] = int64(i + 1)
	}
	refused := fmt.Errorf("ack commands: %w", hostapi.ErrRejected)

	tests := []struct {
		name string
		ack  func([]int64) error
		left []int64
	}{
		{name: "a refused chunk is dropped and the rest still confirmed",
			ack: func(s []int64) error {
				if s[0] == 1 {
					return refused
				}
				return nil
			}},
		{name: "a chunk that did not reach Desklet stays for the next sync",
			ack: func(s []int64) error {
				if s[0] == 1 {
					return nil
				}
				return errors.New("connection reset")
			},
			left: seqs[hostapi.MaxAcks:]},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := &syncAPI{ack: tc.ack}
			c := newSyncConnector(t, api)
			_, err := c.sup.sync.update(func(s *hoststate.Sync) { s.PendingAcks = applied(seqs...) })
			require.NoError(t, err)

			c.ack(t.Context(), applied(seqs...))

			s, err := c.sup.sync.load()
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.left, ackSeqs(s.PendingAcks))
			assert.Len(t, api.acks, 2)
		})
	}
}

func TestConnector_dispatchCrash(t *testing.T) {
	t.Parallel()

	start, err := json.Marshal(hostapi.Start{Run: "run_1", Task: hostapi.Task{ID: "tsk_1", From: hostapi.Author{Role: roleOwner}},
		Agent: hostapi.Agent{Folder: "fld_gone", Runtime: "fake"}})
	require.NoError(t, err)
	api := &syncAPI{ack: func([]int64) error { return nil },
		cmds: []hostapi.Command{{Seq: 7, Kind: hostapi.KindStart, Run: "run_1", Payload: start}}}
	c := newSyncConnector(t, api)
	_, err = c.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
		now := time.Now()
		cfg.UnprotectedAllowedAt = &now
		return nil
	})
	require.NoError(t, err)
	c.sup = NewSupervisor(SupervisorOpts{Dir: c.dir, Log: c.log,
		Rereport: func(context.Context) error { panic("bad state") }})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.ErrorIs(t, c.syncLoop(ctx), context.DeadlineExceeded, "a crashing command does not end the loop")

	s, err := c.dir.LoadSync()
	require.NoError(t, err)
	assert.Equal(t, int64(7), s.Cursor, "the cursor moves past the command, so it is not delivered again")
	assert.Empty(t, s.PendingAcks)
	api.mu.Lock()
	defer api.mu.Unlock()
	assert.Equal(t, [][]hostapi.Ack{{{Seq: 7, Result: hostapi.AckDropped, Reason: reasonCrashed}}}, api.acks,
		"a command that crashed did not take effect")
}
