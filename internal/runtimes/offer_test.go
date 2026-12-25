package runtimes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestOffer_Due(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	d := Detected{Version: "2.1.310", SignedIn: true}
	fp := d.Fingerprint("", "1.0.0", "none")

	tests := []struct {
		name  string
		saved *Offer
		fp    string
		want  bool
	}{
		{name: "nothing cached", fp: fp, want: true},
		{name: "a matching fingerprint", saved: &Offer{Fingerprint: fp, At: now.Add(-48 * time.Hour)}, fp: fp},
		{name: "a new program version", saved: &Offer{Fingerprint: fp, At: now},
			fp: Detected{Version: "2.1.311", SignedIn: true}.Fingerprint("", "1.0.0", "none"), want: true},
		{name: "a failure within the hour waits", saved: &Offer{Fingerprint: fp, Failed: true, At: now.Add(-59 * time.Minute)},
			fp: fp},
		{name: "a failure an hour ago is tried again", saved: &Offer{Fingerprint: fp, Failed: true, At: now.Add(-time.Hour)},
			fp: fp, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			if tt.saved != nil {
				require.NoError(t, SaveOffer(dir, "claude", PaymentKey, *tt.saved))
			}

			got, err := LoadOffer(dir, "claude", PaymentKey)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Due(tt.fp, now))
		})
	}
}

func TestDetected_FingerprintChatGPT(t *testing.T) {
	t.Parallel()

	s, dir := newChatGPTSource(t, nil)
	writeAuth(t, dir, 1, chatGPTNow.Add(10*24*time.Hour))
	d := Detected{Version: "0.172.0", SignedIn: true, Key: gateway.KeyAPI, ChatGPT: s}
	plan, key := d.Fingerprint(PaymentChatGPT, "1.0.0", "seatbelt"), d.Fingerprint(PaymentKey, "1.0.0", "seatbelt")

	path := filepath.Join(dir.Root(), "runtimes", "codex", "auth.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	pro := jwt(map[string]any{"https://api.openai.com/auth": map[string]string{
		"chatgpt_plan_type": "pro", "chatgpt_account_id": "acc",
	}})
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), idToken(), pro, 1)), 0o600))

	assert.NotEqual(t, plan, d.Fingerprint(PaymentChatGPT, "1.0.0", "seatbelt"), "a tier change re-reads the plan's models")
	assert.Equal(t, key, d.Fingerprint(PaymentKey, "1.0.0", "seatbelt"), "the key's models do not depend on the plan")
}
