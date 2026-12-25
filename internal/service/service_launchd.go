package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	launchdLabel = "io.desklet.host"

	// launchd kills a job that has not exited 20 s after bootout
	launchdStopWait = 30 * time.Second
	launchdStopPoll = 100 * time.Millisecond
)

type launchd struct {
	run  Runner
	home string
	uid  int
}

func (l *launchd) location() string {
	return filepath.Join(l.home, "Library", "LaunchAgents", launchdLabel+".plist")
}

func (l *launchd) available(context.Context) error {
	return nil
}

func (l *launchd) hint() string {
	return ""
}

func (l *launchd) domain() string {
	return fmt.Sprintf("gui/%d", l.uid)
}

func (l *launchd) target() string {
	return l.domain() + "/" + launchdLabel
}

func (l *launchd) install(ctx context.Context, spec Spec) error {
	if err := os.MkdirAll(spec.LogDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", spec.LogDir, err)
	}

	if err := writeFile(l.location(), plist(spec)); err != nil {
		return err
	}

	if err := l.bootout(ctx); err != nil {
		return err
	}

	out, err := l.run.Run(ctx, "launchctl", "bootstrap", l.domain(), l.location())
	return runErr("launchctl bootstrap", out, err)
}

func (l *launchd) uninstall(ctx context.Context) error {
	if err := l.bootout(ctx); err != nil {
		return err
	}
	return removeFile(l.location())
}

func (l *launchd) bootout(ctx context.Context) error {
	if !l.loaded(ctx) {
		return nil
	}

	out, err := l.run.Run(ctx, "launchctl", "bootout", l.target())
	if err != nil {
		return runErr("launchctl bootout", out, err)
	}
	return l.waitUnloaded(ctx)
}

// bootout returns while the job is still stopping, and until it is gone bootstrap fails with an I/O error
func (l *launchd) waitUnloaded(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, launchdStopWait)
	defer cancel()

	for l.loaded(ctx) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the running host to stop: %w", ctx.Err())
		case <-time.After(launchdStopPoll):
		}
	}
	return ctx.Err()
}

func (l *launchd) loaded(ctx context.Context) bool {
	_, err := l.run.Run(ctx, "launchctl", "print", l.target())
	return err == nil
}

func (l *launchd) state(ctx context.Context) (installed, running bool, err error) {
	installed, err = exists(l.location())
	if err != nil {
		return false, false, err
	}

	out, err := l.run.Run(ctx, "launchctl", "print", l.target())
	if err != nil {
		return installed, false, nil
	}
	return installed, bytes.Contains(out, []byte("state = running")), nil
}

func plist(spec Spec) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)

	for _, arg := range append([]string{spec.Exe}, spec.Args...) {
		b.WriteString("\t\t<string>" + xmlText(arg) + "</string>\n")
	}

	logPath := xmlText(filepath.Join(spec.LogDir, "launchd.log"))
	b.WriteString(`	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>` + logPath + `</string>
	<key>StandardErrorPath</key>
	<string>` + logPath + `</string>
</dict>
</plist>
`)
	return []byte(b.String())
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
