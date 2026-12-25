package runtimes

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/desklet-io/desklet/internal/gateway"
)

const (
	MCPServer    = "desklet"
	deskletTools = "mcp__" + MCPServer
)

type Adapter struct {
	Bin     string
	Package string
	Version string
}

type Run func(ctx context.Context, args ...string) ([]byte, error)

type Spec struct {
	ID            string
	Name          string
	Program       string
	InstallPage   string
	VersionArgs   []string
	MinVersion    string
	Adapter       *Adapter
	NativeArgs    []string
	Ignore        []string
	HomeEnv       string
	ExecutableEnv string
	LoginArgs     []string
	Plan          *PlanLogin
	SignedIn      func(ctx context.Context, run Run, home string) bool
	Prepare       func(home string, p Prefs) error
	Prefs         func(env []string) Prefs
	Modes         []string
	AskMode       string
	DefaultMode   string
	PassEnv       []string

	Vendor         *gateway.Vendor
	ModelPath      string
	ChatGPT        *ChatGPT
	KeyEnv         map[gateway.KeyKind]string
	KeyPrefixes    map[gateway.KeyKind]string
	KeyName        string
	KeyText        string
	KeyPage        string
	BillingPage    string
	ExtraDomains   []string
	Home           Home
	ProtectedModes []string
	// the sandbox hides the managed policy from the program, so the host reads it instead
	PolicyRefuses func(ctx context.Context, mode string) bool
	ProtectedEnv  func(modelURL, tmp string) []string
	// a nested sandbox fails inside ours, so a protected run keeps the mode ProtectedEnv starts it in
	ProtectedModeFixed bool
	UsageLimit         UsageLimit
}

type PlanLogin struct {
	Name string
	Args []string
	Key  gateway.KeyKind
	Text string
}

type Home struct {
	Owned func(modelURL, network string, p Prefs) map[string][]byte
}

type Prefs struct {
	Model  string
	Effort string
}

func Builtin() []Spec {
	return append([]Spec{claudeSpec(), codexSpec(), geminiSpec()}, extraSpecs()...)
}

func mustJSON(v any) []byte {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

func exitZero(args ...string) func(context.Context, Run, string) bool {
	return func(ctx context.Context, run Run, _ string) bool {
		_, err := run(ctx, args...)
		return err == nil
	}
}

func fileExists(elem ...string) func(context.Context, Run, string) bool {
	return func(_ context.Context, _ Run, home string) bool {
		info, err := os.Stat(filepath.Join(append([]string{home}, elem...)...))
		return err == nil && info.Mode().IsRegular()
	}
}
