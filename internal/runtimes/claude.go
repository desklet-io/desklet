package runtimes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
)

func claudeSpec() Spec {
	return Spec{
		ID:            "claude-code",
		Name:          "Claude Code",
		Program:       "claude",
		InstallPage:   "https://code.claude.com/docs/en/setup",
		VersionArgs:   []string{"--version"},
		MinVersion:    "2.1.303",
		Adapter:       &Adapter{Bin: "claude-agent-acp", Package: "@agentclientprotocol/claude-agent-acp", Version: "0.94.0"},
		HomeEnv:       "CLAUDE_CONFIG_DIR",
		ExecutableEnv: "CLAUDE_CODE_EXECUTABLE",
		LoginArgs:     []string{"auth", "login"},
		SignedIn:      claudeSignedIn,
		Prepare:       claudePermissions,
		Prefs:         claudeUserPrefs,
		Modes:         []string{"default", "acceptEdits", "plan"},
		AskMode:       "plan",
		DefaultMode:   "default",
		Plan: &PlanLogin{Name: "My Claude plan", Args: []string{"setup-token"}, Key: gateway.KeyOAuth,
			Text: "Use your Claude plan only if its terms allow it."},
		Vendor: &gateway.Vendor{
			Upstream:   "https://api.anthropic.com",
			KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "X-Api-Key", gateway.KeyOAuth: "Authorization"},
			Routes: []gateway.Route{
				{Method: "POST", Path: "/v1/messages"},
				{Method: "POST", Path: "/v1/messages/count_tokens"},
				{Method: "GET", Path: "/v1/models"},
			},
			Models: gateway.ModelList{Path: "/v1/models", Headers: map[gateway.KeyKind]map[string]string{
				gateway.KeyAPI:   {"Anthropic-Version": "2023-06-01"},
				gateway.KeyOAuth: {"Anthropic-Version": "2023-06-01", "Anthropic-Beta": "oauth-2025-04-20"},
			}},
		},
		KeyEnv:         map[gateway.KeyKind]string{gateway.KeyAPI: "ANTHROPIC_API_KEY", gateway.KeyOAuth: "CLAUDE_CODE_OAUTH_TOKEN"},
		KeyPrefixes:    map[gateway.KeyKind]string{gateway.KeyAPI: "sk-ant-api", gateway.KeyOAuth: "sk-ant-oat"},
		KeyName:        "an Anthropic API key",
		KeyText:        "an Anthropic API key, or a token from `claude setup-token` if your Claude plan's terms allow it",
		KeyPage:        "https://platform.claude.com/settings/keys",
		Home:           Home{Owned: claudeOwned},
		ProtectedModes: []string{"bypassPermissions"},
		PolicyRefuses:  claudePolicyRefuses,
		UsageLimit:     claudeUsageLimit,
		ProtectedEnv: func(modelURL, tmp string) []string {
			return []string{
				"ANTHROPIC_BASE_URL=" + modelURL, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1",
				"CLAUDE_CODE_TMPDIR=" + tmp,
			}
		},
	}
}

var prefToken = regexp.MustCompile(`^[A-Za-z0-9._\[\]-]{1,64}$`)

func claudeUserPrefs(env []string) Prefs {
	dir := EnvValue(env, "CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Prefs{}
		}
		dir = filepath.Join(home, ".claude")
	}

	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return Prefs{}
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return Prefs{}
	}
	return Prefs{Model: prefValue(settings["model"]), Effort: prefValue(settings["effortLevel"])}
}

func prefValue(v any) string {
	s, _ := v.(string)
	if !prefToken.MatchString(s) {
		return ""
	}
	return s
}

func claudeOwned(modelURL, network string, p Prefs) map[string][]byte {
	permissions := map[string]any{"allow": []string{deskletTools}}
	if network != netproxy.NetworkOpen {
		permissions["deny"] = []string{"WebFetch"}
	}
	settings := map[string]any{
		"sandbox":     map[string]any{"enabled": false},
		"env":         map[string]any{"ANTHROPIC_BASE_URL": modelURL},
		"permissions": permissions,
		"attribution": map[string]any{"commit": "", "pr": ""},
	}
	setPrefs(settings, p)
	return map[string][]byte{"settings.json": mustJSON(settings)}
}

func setPrefs(settings map[string]any, p Prefs) (changed bool) {
	for key, value := range map[string]string{"model": p.Model, "effortLevel": p.Effort} {
		current, present := settings[key]
		switch {
		case value == "" && present:
			delete(settings, key)
		case value != "" && current != value:
			settings[key] = value
		default:
			continue
		}
		changed = true
	}
	return changed
}

func claudeSignedIn(ctx context.Context, run Run, _ string) bool {
	out, _ := run(ctx, "auth", "status", "--json")
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return false
	}
	return status.LoggedIn
}

func claudePermissions(home string, p Prefs) error {
	path := filepath.Join(home, "settings.json")
	settings := map[string]any{}

	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("read %s: %w", path, err)
	default:
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
	}

	perms, _ := settings["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	allow, _ := perms["allow"].([]any)
	allowed := slices.Contains(allow, any(deskletTools))
	prefsChanged := setPrefs(settings, p)
	if perms["disableBypassPermissionsMode"] == "disable" && allowed && !prefsChanged {
		return nil
	}

	perms["disableBypassPermissionsMode"] = "disable"
	if !allowed {
		perms["allow"] = append(allow, deskletTools)
	}
	settings["permissions"] = perms

	data, err = json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	if err := hoststate.WriteFile(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	return nil
}
