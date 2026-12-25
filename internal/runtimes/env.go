package runtimes

import (
	"runtime"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/gateway"
)

const dummyKey = "desklet"

var runAllow = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"npm_config_registry", "npm_config_proxy", "npm_config_https_proxy", "npm_config_cafile",
	"SystemRoot", "SystemDrive", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles",
	"ProgramFiles(x86)", "PATHEXT", "COMSPEC", "OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS",
}

var hostProxyEnv = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "npm_config_proxy",
	"npm_config_https_proxy",
}

var loginAllow = []string{"DISPLAY", "WAYLAND_DISPLAY", "BROWSER"}

func (s Spec) RunEnv(host []string, home, program, tmp string) []string {
	return s.buildEnv(runtime.GOOS, host, home, program, tmp, false)
}

func (s Spec) LoginEnv(host []string, home, program string) []string {
	return s.buildEnv(runtime.GOOS, host, home, program, "", true)
}

type Protected struct {
	Home     string
	Program  string
	Temp     string
	ProxyURL string
	ModelURL string
	Key      gateway.KeyKind
}

func (s Spec) ProtectedRunEnv(host []string, p Protected) []string {
	env := slices.DeleteFunc(s.buildEnv(runtime.GOOS, host, p.Home, p.Program, p.Temp, false), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "HOME" || slices.Contains(hostProxyEnv, name)
	})

	env = append(env, "HOME="+p.Home)
	env = append(env, proxyEnv(p.ProxyURL)...)

	if name := s.KeyEnv[p.Key]; name != "" {
		env = append(env, name+"="+dummyKey)
	}
	if s.ProtectedEnv != nil {
		env = append(env, s.ProtectedEnv(p.ModelURL, p.Temp)...)
	}
	return env
}

func (s Spec) buildEnv(goos string, host []string, home, program, tmp string, login bool) []string {
	fold := goos == "windows"
	env := make([]string, 0, len(runAllow)+8)
	for _, kv := range host {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if allowed(name, runAllow, fold) || allowed(name, s.PassEnv, fold) ||
			login && (allowed(name, loginAllow, fold) || strings.HasPrefix(name, "XDG_")) {
			env = append(env, kv)
		}
	}

	env = append(env, s.HomeEnv+"="+home)
	if s.ExecutableEnv != "" && program != "" {
		env = append(env, s.ExecutableEnv+"="+program)
	}
	if tmp != "" {
		env = append(env, "TMPDIR="+tmp, "TEMP="+tmp, "TMP="+tmp)
	}
	if !login {
		env = append(env, "NO_BROWSER=1")
	}
	return env
}

func allowed(name string, list []string, fold bool) bool {
	for _, a := range list {
		if name == a || fold && strings.EqualFold(name, a) {
			return true
		}
	}
	return false
}

func EnvValue(env []string, name string) string {
	fold := runtime.GOOS == "windows"
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && (k == name || fold && strings.EqualFold(k, name)) {
			return v
		}
	}
	return ""
}
