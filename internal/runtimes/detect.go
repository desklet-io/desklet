package runtimes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	NodeName        = "Node.js 22 or newer"
	NodeInstallPage = "https://nodejs.org/en/download"

	callTimeout = 15 * time.Second
	minNode     = "22.0.0"
)

const (
	ViaNative    = "native"
	ViaPath      = "path"
	ViaInstalled = "installed"
)

const (
	textInstalling = "the ACP adapter is being installed"
	textNeedsNode  = "node and npm are needed to install the ACP adapter"
)

const envAdapterPath = "DESKLET_ADAPTER_PATH"

type Payment string

const (
	PaymentChatGPT Payment = "chatgpt"
	PaymentKey     Payment = "key"
)

type Way struct {
	Payment Payment
	Ready   bool
	Refused bool
}

type Detected struct {
	Spec         Spec
	Program      string
	Version      string
	Launch       []string
	Via          string
	SignedIn     bool
	Problem      string
	NeedsInstall bool
	Key          gateway.KeyKind
	Prefs        Prefs
	ChatGPT      *ChatGPTSource
	env          []string
	node         string
	adapter      string
}

type Report struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	SignedIn bool   `json:"signed_in"`
	Ways     []Way  `json:"-"`
}

// in the default order: the ChatGPT plan before the key
func (d Detected) Ways() []Way {
	var ways []Way
	if d.ChatGPT != nil {
		err := d.ChatGPT.Check()
		ways = append(ways, Way{Payment: PaymentChatGPT, Ready: err == nil, Refused: errors.Is(err, ErrSignInRefused)})
	}
	for kind := range d.Spec.KeyEnv {
		if kind != gateway.KeyChatGPT {
			return append(ways, Way{Payment: PaymentKey, Ready: d.Key != ""})
		}
	}
	return ways
}

func (d Detected) NeedsNode() bool {
	return d.Problem == textNeedsNode
}

func (d Detected) Runnable() bool {
	return d.Problem == "" && len(d.Launch) > 0
}

func (d Detected) Report(protected bool) (Report, bool) {
	if !d.Runnable() && !d.NeedsInstall {
		return Report{}, false
	}
	r := Report{ID: d.Spec.ID, Name: d.Spec.Name, Version: d.Version, SignedIn: d.SignedIn}
	if !protected {
		return r, true
	}

	ways := d.Ways()
	r.SignedIn = slices.ContainsFunc(ways, func(w Way) bool { return w.Ready })
	if len(ways) > 1 {
		r.Ways = ways
	}
	return r, true
}

func (d Detected) ReadPaths() []string {
	paths := append([]string{installRoot(d.Program)}, shimRoots(d.Program)...)
	paths = append(append(paths, installRoot(d.adapter)), shimRoots(d.adapter)...)
	return readRoots(append(paths, nodePrefix(d.node))...)
}

func readRoots(paths ...string) []string {
	home, _ := os.UserHomeDir()
	rules := sandbox.DefaultReadListRules(runtime.GOOS, home)
	rules.Agents = nil

	var roots []string
	for _, p := range paths {
		if p != "" && !slices.Contains(roots, p) && rules.Refusal(p) == "" {
			roots = append(roots, p)
		}
	}
	return roots
}

func nodePrefix(node string) string {
	root := installRoot(node)
	if filepath.Base(root) == "bin" {
		return filepath.Dir(root)
	}
	return root
}

func installRoot(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if before, _, ok := strings.Cut(path, modulesDir); ok {
		return before
	}
	return filepath.Dir(path)
}

func Detect(ctx context.Context, specs []Spec, dir *hoststate.Dir, env []string) []Detected {
	writable, _ := AgentWritable(dir)
	hostEnv := env
	env = SafeEnv(env, writable)

	out := make([]Detected, 0, len(specs))
	for _, s := range specs {
		home, err := dir.RuntimeHome(s.ID)
		if err != nil {
			out = append(out, Detected{Spec: s, Problem: err.Error()})
			continue
		}
		d := detect(ctx, s, home, dir.Adapters(), env, s.prefs(hostEnv), EnvValue(hostEnv, envAdapterPath) == "1")
		if kind, err := s.StoredKind(dir); err == nil {
			d.Key = kind
		}
		out = append(out, d)
	}
	return out
}

func detect(ctx context.Context, s Spec, home, adapters string, env []string, prefs Prefs, pathAdapter bool) Detected {
	d := Detected{Spec: s, Prefs: prefs, env: env}

	if err := prepareHome(s, home, prefs); err != nil {
		d.Problem = err.Error()
		return d
	}

	program, ok := lookPath(s.Program, env)
	if !ok {
		d.Problem = s.Name + " is not installed"
		return d
	}
	d.Program = program

	runEnv := s.RunEnv(env, home, program, "")
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		return call(ctx, runEnv, home, program, args...)
	}

	out, _ := run(ctx, s.VersionArgs...)
	d.Version = parseVersion(out)
	if d.Version == "" {
		d.Problem = "could not read the " + s.Name + " version"
		return d
	}
	if s.MinVersion != "" && !atLeast(d.Version, s.MinVersion) {
		d.Problem = fmt.Sprintf("%s %s is older than %s", s.Name, d.Version, s.MinVersion)
		return d
	}

	d.launch(ctx, runEnv, home, adapters, pathAdapter)

	d.SignedIn = s.SignedIn(ctx, run, home)
	return d
}

func (s Spec) prefs(env []string) Prefs {
	if s.Prefs == nil {
		return Prefs{}
	}
	return s.Prefs(env)
}

func prepareHome(s Spec, home string, prefs Prefs) error {
	if home == "" {
		return fmt.Errorf("no config folder for %s", s.Name)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create the %s config folder: %w", s.Name, err)
	}
	if s.Prepare == nil {
		return nil
	}
	if err := s.Prepare(home, prefs); err != nil {
		return fmt.Errorf("prepare the %s config folder: %w", s.Name, err)
	}
	return nil
}

func (d *Detected) launch(ctx context.Context, env []string, dir, adapters string, pathAdapter bool) {
	s := d.Spec
	if s.Adapter == nil {
		d.Launch, d.Via = append([]string{d.Program}, s.NativeArgs...), ViaNative
		d.node, _ = lookPath("node", env)
		return
	}

	if pathAdapter && d.launchPath(ctx, env, dir) {
		return
	}

	node, ok := lookPath("node", env)
	if ok {
		out, _ := call(ctx, env, dir, node, "--version")
		v := parseVersion(out)
		ok = v != "" && atLeast(v, minNode)
	}
	if !ok {
		d.Problem = textNeedsNode
		return
	}
	d.node = node

	installed := AdapterDir(adapters, *s.Adapter)
	if main, err := adapterMain(installed, *s.Adapter); err == nil {
		d.Launch, d.Via, d.adapter = []string{node, main}, ViaInstalled, main
		return
	}
	if _, ok := lookPath("npm", env); !ok {
		d.Problem = textNeedsNode
		return
	}
	d.Via, d.NeedsInstall, d.Problem = ViaInstalled, true, textInstalling
}

func (d *Detected) launchPath(ctx context.Context, env []string, dir string) bool {
	bin, ok := lookPath(d.Spec.Adapter.Bin, env)
	if !ok {
		return false
	}

	out, _ := call(ctx, env, dir, bin, "--version")
	if v := parseVersion(out); v == "" || !atLeast(v, d.Spec.Adapter.Version) {
		return false
	}

	d.Launch, d.Via, d.adapter = []string{bin}, ViaPath, bin
	d.node, _ = lookPath("node", env)
	return true
}

func call(ctx context.Context, env []string, dir, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	cmd := proc.Command(ctx, name, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

func parseVersion(out []byte) string {
	return versionPattern.FindString(string(out))
}

func atLeast(v, floor string) bool {
	a, b := strings.Split(v, "."), strings.Split(floor, ".")
	for i := range 3 {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return true
}

func lookPath(name string, env []string) (string, bool) {
	if name == "" {
		return "", false
	}
	if strings.ContainsAny(name, `/\`) {
		return executable(name, env)
	}

	for _, dir := range programDirs(EnvValue(env, "PATH")) {
		if path, ok := executable(filepath.Join(dir, name), env); ok {
			return path, true
		}
	}
	return "", false
}

func programDirs(pathEnv string) []string {
	return slices.DeleteFunc(filepath.SplitList(pathEnv), func(dir string) bool {
		return !filepath.IsAbs(dir) || folders.OnWindowsDrive(dir)
	})
}

func executable(path string, env []string) (string, bool) {
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		return path, err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
	}

	exts := strings.Split(strings.ToLower(EnvValue(env, "PATHEXT")), ";")
	if len(exts) == 1 && exts[0] == "" {
		exts = []string{".com", ".exe", ".bat", ".cmd"}
	}
	if filepath.Ext(path) != "" {
		exts = append([]string{""}, exts...)
	}
	for _, ext := range exts {
		if info, err := os.Stat(path + ext); err == nil && info.Mode().IsRegular() {
			return path + ext, true
		}
	}
	return "", false
}
