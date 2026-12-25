//go:build fakeacp

package runtimes

import (
	"cmp"
	"context"
	"os"

	"github.com/desklet-io/desklet/internal/gateway"
)

func extraSpecs() []Spec {
	return []Spec{{
		ID:          "fake",
		Name:        "Fake agent",
		Program:     os.Getenv("DESKLET_FAKE_ACP"),
		VersionArgs: []string{"--version"},
		NativeArgs:  []string{},
		Ignore:      []string{".fakeacp"},
		HomeEnv:     "FAKE_ACP_HOME",
		PassEnv:     []string{"FAKE_ACP_RECORD"},
		AskMode:     "plan",
		DefaultMode: "default",
		SignedIn:    func(context.Context, Run, string) bool { return true },
		Vendor: &gateway.Vendor{
			Upstream:   cmp.Or(os.Getenv("DESKLET_FAKE_MODEL_UPSTREAM"), "https://model.invalid"),
			KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "X-Api-Key"},
			Routes:     []gateway.Route{{Method: "POST", Path: "/v1/messages"}},
			Models:     gateway.ModelList{Path: "/v1/models"},
		},
		UsageLimit:  claudeUsageLimit,
		KeyEnv:      map[gateway.KeyKind]string{gateway.KeyAPI: "FAKE_ACP_MODEL_KEY"},
		KeyPrefixes: map[gateway.KeyKind]string{gateway.KeyAPI: "fake-"},
		Home: Home{Owned: func(modelURL, _ string, _ Prefs) map[string][]byte {
			return map[string][]byte{"settings.json": mustJSON(map[string]any{"modelURL": modelURL})}
		}},
		ProtectedEnv: func(modelURL, _ string) []string {
			return []string{"FAKE_ACP_MODEL_URL=" + modelURL}
		},
	}}
}
