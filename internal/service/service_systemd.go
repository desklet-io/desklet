package service

import (
	"context"
	"path/filepath"
	"strings"
)

const systemdUnit = "desklet-host.service"

type systemd struct {
	run        Runner
	configHome string
}

func (s *systemd) location() string {
	return filepath.Join(s.configHome, "systemd", "user", systemdUnit)
}

func (s *systemd) available(ctx context.Context) error {
	return s.systemctl(ctx, "show", "--property=Version")
}

func (s *systemd) hint() string {
	return "To keep the host running while you are logged out, run: loginctl enable-linger $USER"
}

func (s *systemd) install(ctx context.Context, spec Spec) error {
	if err := writeFile(s.location(), unit(spec)); err != nil {
		return err
	}

	for _, args := range [][]string{{"daemon-reload"}, {"enable", systemdUnit}, {"restart", systemdUnit}} {
		if err := s.systemctl(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *systemd) uninstall(ctx context.Context) error {
	ok, err := exists(s.location())
	if err != nil || !ok {
		return err
	}

	if err := s.systemctl(ctx, "disable", "--now", systemdUnit); err != nil {
		return err
	}

	if err := removeFile(s.location()); err != nil {
		return err
	}
	return s.systemctl(ctx, "daemon-reload")
}

func (s *systemd) state(ctx context.Context) (installed, running bool, err error) {
	enabled, _ := s.run.Run(ctx, "systemctl", "--user", "is-enabled", systemdUnit)
	active, _ := s.run.Run(ctx, "systemctl", "--user", "is-active", systemdUnit)
	return strings.TrimSpace(string(enabled)) == "enabled", strings.TrimSpace(string(active)) == "active", nil
}

func (s *systemd) systemctl(ctx context.Context, args ...string) error {
	out, err := s.run.Run(ctx, "systemctl", append([]string{"--user"}, args...)...)
	return runErr("systemctl --user "+strings.Join(args, " "), out, err)
}

func unit(spec Spec) []byte {
	words := make([]string, 0, len(spec.Args)+1)
	for _, arg := range append([]string{spec.Exe}, spec.Args...) {
		words = append(words, systemdQuote(arg))
	}

	return []byte(`[Unit]
Description=Desklet Host

[Service]
ExecStart=` + strings.Join(words, " ") + `
Restart=on-failure
RestartSec=5
KillMode=mixed
TimeoutStopSec=20

[Install]
WantedBy=default.target
`)
}

func systemdQuote(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s)
	if s == "" || strings.ContainsAny(s, " \t'\"\\;") {
		return `"` + s + `"`
	}
	return s
}
