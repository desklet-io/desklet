package runtimes

import (
	"strconv"

	"github.com/desklet-io/desklet/internal/gateway"
)

// the host reads and refreshes the sign-in in auth.json, so it must never move to the system keyring
const codexFileStore = `cli_auth_credentials_store="file"`

func codexSpec() Spec {
	return Spec{
		ID:            "codex",
		Name:          "Codex",
		Program:       "codex",
		InstallPage:   "https://developers.openai.com/codex/cli",
		VersionArgs:   []string{"--version"},
		MinVersion:    "0.160.1",
		Adapter:       &Adapter{Bin: "codex-acp", Package: "@agentclientprotocol/codex-acp", Version: "2.2.2"},
		HomeEnv:       "CODEX_HOME",
		ExecutableEnv: "CODEX_PATH",
		LoginArgs:     []string{"-c", codexFileStore, "login"},
		SignedIn:      exitZero("-c", codexFileStore, "login", "status"),
		Modes:         []string{"read-only", "workspace-write", "agent"},
		AskMode:       "read-only",
		DefaultMode:   "workspace-write",
		Vendor: &gateway.Vendor{
			Upstream:   "https://api.openai.com",
			KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "Authorization"},
			Routes:     []gateway.Route{{Method: "POST", Path: "/v1/responses"}, {Method: "GET", Path: "/v1/models"}},
			Models:     gateway.ModelList{Path: "/v1/models"},
			Credits: gateway.Credits{Path: "/v1/responses", Empty: `"insufficient_quota"`,
				Body: `{"model":"gpt-4o-mini","input":"ok","max_output_tokens":16,"store":false}`},
		},
		ChatGPT: &ChatGPT{ //nolint:gosec // Codex's public OAuth client id, not a secret
			Upstream: "https://chatgpt.com",
			Path:     "/backend-api/codex",
			Routes: []gateway.Route{
				{Method: "POST", Path: "/backend-api/codex/responses"}, {Method: "GET", Path: "/backend-api/codex/models"},
			},
			TokenURL: "https://auth.openai.com/oauth/token",
			ClientID: "app_EMoamEEZ73f0CkXaXp7hrann",
		},
		ModelPath:   "/v1",
		KeyEnv:      map[gateway.KeyKind]string{gateway.KeyAPI: "DESKLET_MODEL_KEY", gateway.KeyChatGPT: "DESKLET_MODEL_KEY"},
		KeyPrefixes: map[gateway.KeyKind]string{gateway.KeyAPI: "sk-"},
		KeyName:     "an OpenAI API key",
		KeyText: "an OpenAI API key, billed by use, only without a ChatGPT plan; " +
			"with a plan, run `desklet host login codex` instead",
		KeyPage:     "https://platform.openai.com/api-keys",
		BillingPage: "https://platform.openai.com/settings/organization/billing",
		Home:        Home{Owned: codexOwned},
		ProtectedEnv: func(string, string) []string {
			// codex-acp sends each mode's own sandbox policy per turn, so the outer sandbox is the boundary
			return []string{"INITIAL_AGENT_MODE=agent-full-access"}
		},
		ProtectedModeFixed: true,
		UsageLimit:         codexUsageLimit,
	}
}

func codexOwned(modelURL, _ string, _ Prefs) map[string][]byte {
	config := `model_provider = "desklet"
check_for_update_on_startup = false

[model_providers.desklet]
name = "Desklet"
base_url = ` + strconv.Quote(modelURL) + `
env_key = "DESKLET_MODEL_KEY"
wire_api = "responses"

[analytics]
enabled = false

[features]
plugins = false
`
	return map[string][]byte{"config.toml": []byte(config)}
}
