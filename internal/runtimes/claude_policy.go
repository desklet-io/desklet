package runtimes

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"time"
)

const (
	claudeManagedDir = "/Library/Application Support/ClaudeCode"
	managedPrefsDir  = "/Library/Managed Preferences"
	claudePrefs      = "com.anthropic.claudecode"
	plutilTimeout    = 15 * time.Second
)

type policyFile struct {
	path  string
	plist bool
}

func claudePolicyRefuses(ctx context.Context, mode string) bool {
	if mode != "bypassPermissions" || runtime.GOOS != "darwin" {
		return false
	}
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return bypassDisabled(ctx, claudePolicyFiles(claudeManagedDir, managedPrefsDir, name))
}

func claudePolicyFiles(dir, prefsDir, userName string) []policyFile {
	out := []policyFile{{path: filepath.Join(dir, "managed-settings.json")}}
	dropIns, _ := filepath.Glob(filepath.Join(dir, "managed-settings.d", "*.json"))
	for _, p := range dropIns {
		out = append(out, policyFile{path: p})
	}

	if userName != "" {
		out = append(out, policyFile{path: filepath.Join(prefsDir, userName, claudePrefs+".plist"), plist: true})
	}
	return append(out, policyFile{path: filepath.Join(prefsDir, claudePrefs+".plist"), plist: true})
}

// fail closed: a policy file that exists but cannot be read counts as disabling bypass
func bypassDisabled(ctx context.Context, files []policyFile) bool {
	for _, f := range files {
		data, err := readPolicy(ctx, f)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return true
		}

		var p struct {
			Permissions struct {
				DisableBypassPermissionsMode string `json:"disableBypassPermissionsMode"`
			} `json:"permissions"`
		}
		if json.Unmarshal(data, &p) != nil || p.Permissions.DisableBypassPermissionsMode == "disable" {
			return true
		}
	}
	return false
}

func readPolicy(ctx context.Context, f policyFile) ([]byte, error) {
	if !f.plist {
		return os.ReadFile(f.path)
	}
	if _, err := os.Stat(f.path); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, plutilTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", "--", f.path).Output()
}
