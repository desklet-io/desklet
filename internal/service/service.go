package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type Spec struct {
	Exe    string
	Args   []string
	LogDir string
}

type Opts struct {
	Runner     Runner
	GOOS       string
	Home       string
	ConfigHome string
	UID        int
	User       string
}

type manager interface {
	available(ctx context.Context) error
	install(ctx context.Context, spec Spec) error
	uninstall(ctx context.Context) error
	state(ctx context.Context) (installed, running bool, err error)
	location() string
	hint() string
}

type Service struct {
	m manager
}

func New(opts Opts) (*Service, error) {
	if opts.Runner == nil {
		opts.Runner = ExecRunner{}
	}

	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}

	if opts.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find home folder: %w", err)
		}
		opts.Home = home
	}

	switch opts.GOOS {
	case "darwin":
		if opts.UID == 0 {
			opts.UID = os.Getuid()
		}
		return &Service{m: &launchd{run: opts.Runner, home: opts.Home, uid: opts.UID}}, nil
	case "windows":
		if opts.User == "" {
			u, err := user.Current()
			if err != nil {
				return nil, fmt.Errorf("look up current user: %w", err)
			}
			opts.User = u.Username
		}
		return &Service{m: &schtasks{run: opts.Runner, user: opts.User}}, nil
	default:
		if opts.ConfigHome == "" {
			opts.ConfigHome = os.Getenv("XDG_CONFIG_HOME")
		}
		if opts.ConfigHome == "" {
			opts.ConfigHome = filepath.Join(opts.Home, ".config")
		}
		return &Service{m: &systemd{run: opts.Runner, configHome: opts.ConfigHome}}, nil
	}
}

func (s *Service) Available(ctx context.Context) error {
	return s.m.available(ctx)
}

func (s *Service) Install(ctx context.Context, spec Spec) error {
	if err := checkSpec(spec); err != nil {
		return err
	}
	return s.m.install(ctx, spec)
}

// a line break in a path would add directives to the systemd unit
func checkSpec(spec Spec) error {
	values := append([]string{spec.Exe, spec.LogDir}, spec.Args...)
	for _, v := range values {
		if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("install the service: %q contains a control character", v)
		}
	}
	return nil
}

func (s *Service) Uninstall(ctx context.Context) error {
	return s.m.uninstall(ctx)
}

func (s *Service) State(ctx context.Context) (installed, running bool, err error) {
	return s.m.state(ctx)
}

func (s *Service) Location() string {
	return s.m.location()
}

func (s *Service) Hint() string {
	return s.m.hint()
}

func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find executable: %w", err)
	}

	onPath, _ := exec.LookPath("desklet")
	return pickExe(exe, onPath), nil
}

// the PATH link survives a Homebrew upgrade, the Cellar path it points to does not
func pickExe(exe, onPath string) string {
	if onPath == "" {
		return exe
	}

	abs, err := filepath.Abs(onPath)
	if err != nil {
		return exe
	}

	if sameFile(abs, exe) {
		return abs
	}
	return exe
}

func sameFile(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", path, err)
	}
	return true, nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}

func runErr(what string, out []byte, err error) error {
	if err == nil {
		return nil
	}

	const maxOut = 500
	if len(out) > maxOut {
		out = out[:maxOut]
	}

	if msg := strings.TrimSpace(string(out)); msg != "" {
		return fmt.Errorf("%s: %w: %s", what, err, msg)
	}
	return fmt.Errorf("%s: %w", what, err)
}
