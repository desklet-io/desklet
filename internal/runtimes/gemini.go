package runtimes

import (
	"path/filepath"

	"github.com/desklet-io/desklet/internal/gateway"
)

func geminiSpec() Spec {
	return Spec{
		ID:          "gemini",
		Name:        "Gemini CLI",
		Program:     "gemini",
		InstallPage: "https://geminicli.com/docs/get-started/installation/",
		VersionArgs: []string{"--version"},
		MinVersion:  "0.65.0",
		NativeArgs:  []string{"--acp"},
		HomeEnv:     "GEMINI_CLI_HOME",
		SignedIn:    fileExists(".gemini", "oauth_creds.json"),
		Modes:       []string{"default", "autoEdit", "plan"},
		AskMode:     "plan",
		DefaultMode: "default",
		Vendor: &gateway.Vendor{
			Upstream:   "https://generativelanguage.googleapis.com",
			KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "X-Goog-Api-Key"},
			Routes: []gateway.Route{
				{Method: "POST", Path: "/v1beta/models/*:streamGenerateContent"},
				{Method: "POST", Path: "/v1beta/models/*:generateContent"},
				{Method: "POST", Path: "/v1beta/models/*:countTokens"},
			},
			Models: gateway.ModelList{Path: "/v1beta/models"},
		},
		KeyEnv:      map[gateway.KeyKind]string{gateway.KeyAPI: "GEMINI_API_KEY"},
		KeyPrefixes: map[gateway.KeyKind]string{gateway.KeyAPI: "AIza"},
		KeyName:     "a Gemini API key",
		KeyText:     "a Gemini API key",
		KeyPage:     "https://aistudio.google.com/apikey",
		Home:        Home{Owned: geminiOwned},
		UsageLimit:  geminiUsageLimit,
		ProtectedEnv: func(modelURL, _ string) []string {
			return []string{"GOOGLE_GEMINI_BASE_URL=" + modelURL}
		},
	}
}

func geminiOwned(_, _ string, _ Prefs) map[string][]byte {
	return map[string][]byte{filepath.Join(".gemini", "settings.json"): mustJSON(map[string]any{
		"security": map[string]any{"auth": map[string]any{"selectedType": "gemini-api-key"}},
		"privacy":  map[string]any{"usageStatisticsEnabled": false},
	})}
}
