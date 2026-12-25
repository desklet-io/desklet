//go:build release

package desklet

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var securityOpt = regexp.MustCompile(`--security-opt ([a-z]+=[a-z-]+)`)

func TestImage_Snapshot(t *testing.T) {
	image := snapshotImage(t, "linux/"+runtime.GOARCH)

	doc, err := os.ReadFile(filepath.Join("docs", "server.md"))
	require.NoError(t, err)
	args := []string{"run", "--rm"}
	for _, m := range securityOpt.FindAllStringSubmatch(string(doc), -1) {
		if slices.Contains(args, m[1]) || strings.HasPrefix(m[1], "apparmor=") && !appArmorEnabled() {
			continue
		}
		args = append(args, "--security-opt", m[1])
	}
	require.Contains(t, args, "seccomp=unconfined", "docs/server.md names no --security-opt for the host container")

	cmd := exec.Command("docker", append(args, image, "host", "doctor")...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()

	var v struct {
		Protection struct {
			State     string `json:"state"`
			Mechanism string `json:"mechanism"`
			Reason    string `json:"reason"`
		} `json:"protection"`
	}
	require.NoError(t, json.Unmarshal(out, &v), "docker %s: %v: %s (with AppArmor on, load the desklet-host "+
		"profile of docs/server.md first)", strings.Join(args, " "), runErr, stderr.String())
	assert.Equal(t, "on", v.Protection.State, "the options of docs/server.md keep protection on: %s", v.Protection.Reason)
	assert.Equal(t, "bwrap", v.Protection.Mechanism)
	assert.NoError(t, runErr, "doctor exits 1 when protection is unavailable")
}

func snapshotImage(t *testing.T, platform string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("dist", "artifacts.json"))
	require.NoError(t, err, "run make release-snapshot first")

	var artifacts []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Extra struct {
			Platforms []string `json:"Platforms"`
		} `json:"extra"`
	}
	require.NoError(t, json.Unmarshal(raw, &artifacts))
	for _, a := range artifacts {
		if a.Type == "Docker Image" && !strings.Contains(a.Name, ":latest") && slices.Equal(a.Extra.Platforms, []string{platform}) {
			return a.Name
		}
	}
	t.Fatalf("dist/artifacts.json has no %s image", platform)
	return ""
}

func appArmorEnabled() bool {
	enabled, err := os.ReadFile("/sys/module/apparmor/parameters/enabled")
	return err == nil && strings.TrimSpace(string(enabled)) == "Y"
}
