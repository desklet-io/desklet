package runtimes

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/desklet-io/desklet/internal/gateway"
)

func TestSpec_buildEnv(t *testing.T) {
	t.Parallel()

	claude := claudeSpec()
	host := []string{
		"PATH=/usr/bin", "HOME=/Users/me", "ANTHROPIC_API_KEY=sk-test", "CLAUDE_CODE_OAUTH_TOKEN=tok",
		"DESKLET_HOST_DIR=/Users/me/.desklet/host", "SSH_AUTH_SOCK=/tmp/agent", "CLAUDE_CONFIG_DIR=/Users/me/.claude",
		"https_proxy=http://proxy:3128", "DISPLAY=:0", "XDG_RUNTIME_DIR=/run/user/1",
	}

	tests := []struct {
		name  string
		goos  string
		host  []string
		login bool
		want  []string
	}{
		{
			name: "run",
			goos: "darwin",
			host: host,
			want: []string{
				"PATH=/usr/bin", "HOME=/Users/me", "https_proxy=http://proxy:3128",
				"CLAUDE_CONFIG_DIR=/h/claude-code", "CLAUDE_CODE_EXECUTABLE=/bin/claude",
				"TMPDIR=/t", "TEMP=/t", "TMP=/t", "NO_BROWSER=1",
			},
		},
		{
			name:  "login",
			goos:  "linux",
			host:  host,
			login: true,
			want: []string{
				"PATH=/usr/bin", "HOME=/Users/me", "https_proxy=http://proxy:3128", "DISPLAY=:0", "XDG_RUNTIME_DIR=/run/user/1",
				"CLAUDE_CONFIG_DIR=/h/claude-code", "CLAUDE_CODE_EXECUTABLE=/bin/claude",
			},
		},
		{
			name: "windows names fold case",
			goos: "windows",
			host: []string{"Path=C:\\bin", "ComSpec=C:\\cmd.exe", "Anthropic_Api_Key=sk-test"},
			want: []string{
				"Path=C:\\bin", "ComSpec=C:\\cmd.exe",
				"CLAUDE_CONFIG_DIR=/h/claude-code", "CLAUDE_CODE_EXECUTABLE=/bin/claude",
				"TMPDIR=/t", "TEMP=/t", "TMP=/t", "NO_BROWSER=1",
			},
		},
		{
			name: "unix names keep case",
			goos: "linux",
			host: []string{"Path=/usr/bin", "PATH=/bin"},
			want: []string{
				"PATH=/bin", "CLAUDE_CONFIG_DIR=/h/claude-code", "CLAUDE_CODE_EXECUTABLE=/bin/claude",
				"TMPDIR=/t", "TEMP=/t", "TMP=/t", "NO_BROWSER=1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := "/t"
			if tt.login {
				tmp = ""
			}
			assert.Equal(t, tt.want, claude.buildEnv(tt.goos, tt.host, "/h/claude-code", "/bin/claude", tmp, tt.login))
		})
	}
}

func TestSpec_ProtectedRunEnv(t *testing.T) {
	t.Parallel()

	specs := Builtin()
	host := []string{
		"PATH=/usr/bin", "HOME=/Users/me", "ANTHROPIC_API_KEY=sk-real", "OPENAI_API_KEY=sk-real", "GEMINI_API_KEY=real",
		"HTTPS_PROXY=http://corp:3128", "npm_config_proxy=http://corp:3128",
	}
	p := Protected{Home: "/h/home", Temp: "/t", ProxyURL: "http://127.0.0.1:4000", ModelURL: "http://127.0.0.1:5000/model/s"}

	tests := []struct {
		name string
		spec Spec
		key  gateway.KeyKind
		want []string
	}{
		{name: "claude with an API key", spec: specs[0], key: gateway.KeyAPI,
			want: []string{"ANTHROPIC_API_KEY=desklet", "ANTHROPIC_BASE_URL=http://127.0.0.1:5000/model/s", "CLAUDE_CODE_TMPDIR=/t"}},
		{name: "claude with a setup token", spec: specs[0], key: gateway.KeyOAuth,
			want: []string{"CLAUDE_CODE_OAUTH_TOKEN=desklet"}},
		{name: "codex", spec: specs[1], key: gateway.KeyAPI,
			want: []string{"DESKLET_MODEL_KEY=desklet", "INITIAL_AGENT_MODE=agent-full-access"}},
		{name: "gemini", spec: specs[2], key: gateway.KeyAPI,
			want: []string{"GEMINI_API_KEY=desklet", "GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:5000/model/s"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p.Key = tt.key
			env := tt.spec.ProtectedRunEnv(host, p)

			for _, kv := range tt.want {
				assert.Contains(t, env, kv)
			}
			assert.Contains(t, env, "HOME=/h/home")
			assert.Contains(t, env, "HTTPS_PROXY=http://127.0.0.1:4000")
			assert.Contains(t, env, "npm_config_proxy=http://127.0.0.1:4000")
			assert.Contains(t, env, "NO_PROXY=127.0.0.1,localhost")
			for _, kv := range env {
				assert.NotContains(t, kv, "real")
				assert.NotContains(t, kv, "corp")
				assert.NotContains(t, kv, "/Users/me")
			}
		})
	}
}
