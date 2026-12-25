package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reply struct {
	prefix string
	out    string
	fail   bool
	times  int
}

type recorder struct {
	replies []reply
	calls   []string
	onCall  func(args []string)
}

func (r *recorder) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, call)
	if r.onCall != nil {
		r.onCall(args)
	}

	for i, rp := range r.replies {
		if strings.HasPrefix(call, rp.prefix) {
			switch {
			case rp.times == 1:
				r.replies = slices.Delete(r.replies, i, i+1)
			case rp.times > 1:
				r.replies[i].times--
			}
			if rp.fail {
				return []byte(rp.out), errors.New("exit status 1")
			}
			return []byte(rp.out), nil
		}
	}
	return nil, nil
}

var testSpec = Spec{
	Exe:    "/opt/homebrew/bin/desklet",
	Args:   []string{"host", "run", "--service", "--host-dir", "/Users/a b/my host", "--max-runs", "3"},
	LogDir: "/Users/a b/my host/logs",
}

func TestService_files(t *testing.T) {
	winSpec := Spec{Exe: `C:\Program Files\Desklet\desklet.exe`, Args: []string{"host", "run", "--service", "--host-dir",
		`C:\Users\a b\host\`, "--max-runs", "3"}}

	tests := []struct {
		name string
		got  string
		want []string
	}{
		{name: "plist", got: string(plist(Spec{Exe: testSpec.Exe, Args: []string{"--host-dir", "/tmp/<a&b>"},
			LogDir: testSpec.LogDir})), want: []string{
			"<key>Label</key>\n\t<string>io.desklet.host</string>",
			"<string>/opt/homebrew/bin/desklet</string>\n\t\t<string>--host-dir</string>\n\t\t<string>/tmp/&lt;a&amp;b&gt;</string>",
			"<key>RunAtLoad</key>\n\t<true/>",
			"<key>SuccessfulExit</key>\n\t\t<false/>",
			"<key>ThrottleInterval</key>\n\t<integer>10</integer>",
			"<key>StandardOutPath</key>\n\t<string>" + filepath.Join(testSpec.LogDir, "launchd.log") + "</string>",
			"<key>StandardErrorPath</key>\n\t<string>" + filepath.Join(testSpec.LogDir, "launchd.log") + "</string>",
		}},
		{name: "unit", got: string(unit(Spec{Exe: "/usr/bin/desklet", Args: []string{"host", "run", "--service",
			"--host-dir", `/home/a b/100%$x"`}})), want: []string{
			"ExecStart=/usr/bin/desklet host run --service --host-dir \"/home/a b/100%%$$x\\\"\"\n",
			"Restart=on-failure\n", "RestartSec=5\n", "KillMode=mixed\n", "TimeoutStopSec=20\n",
			"[Install]\nWantedBy=default.target\n",
		}},
		{name: "task", got: taskXML(winSpec, `PC\a&b`), want: []string{
			"<LogonTrigger>\n      <Enabled>true</Enabled>\n      <UserId>PC\\a&amp;b</UserId>",
			"<Interval>PT5M</Interval>",
			"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
			"<RunLevel>LeastPrivilege</RunLevel>",
			"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
			"<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>",
			"<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>",
			"<RestartOnFailure>\n      <Interval>PT1M</Interval>\n      <Count>999</Count>",
			`<Command>C:\Program Files\Desklet\desklet.exe</Command>`,
			`<Arguments>host run --service --host-dir &#34;C:\Users\a b\host\\&#34; --max-runs 3</Arguments>`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, w := range tt.want {
				assert.Contains(t, tt.got, w)
			}
		})
	}
}

func TestService_install(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		replies []reply
		want    []string
		file    func(home string) string
		spec    func(Spec) Spec
		err     string
	}{
		{name: "launchd reinstall waits until the old job is gone", goos: "darwin", replies: []reply{
			{prefix: "launchctl print", times: 2}, {prefix: "launchctl print", fail: true},
		}, want: []string{
			"launchctl print gui/501/io.desklet.host",
			"launchctl bootout gui/501/io.desklet.host",
			"launchctl print gui/501/io.desklet.host",
			"launchctl print gui/501/io.desklet.host",
			"launchctl bootstrap gui/501 " + filepath.Join("{home}", "Library", "LaunchAgents", "io.desklet.host.plist"),
		}, file: func(home string) string {
			return filepath.Join(home, "Library", "LaunchAgents", "io.desklet.host.plist")
		}},
		{name: "launchd first install", goos: "darwin", replies: []reply{{prefix: "launchctl print", fail: true}}, want: []string{
			"launchctl print gui/501/io.desklet.host",
			"launchctl bootstrap gui/501 " + filepath.Join("{home}", "Library", "LaunchAgents", "io.desklet.host.plist"),
		}},
		{name: "systemd", goos: "linux", want: []string{
			"systemctl --user daemon-reload",
			"systemctl --user enable desklet-host.service",
			"systemctl --user restart desklet-host.service",
		}, file: func(home string) string { return filepath.Join(home, "xdg", "systemd", "user", "desklet-host.service") }},
		{name: "schtasks", goos: "windows", replies: []reply{{prefix: "schtasks /End", fail: true}}, want: []string{
			"schtasks /Create /TN Desklet Host /XML {xml} /F",
			"schtasks /End /TN Desklet Host",
			"schtasks /Run /TN Desklet Host",
		}},
		{name: "systemd: a line break in the host dir is refused", goos: "linux", spec: lineBreakHostDir,
			err: "control character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			rec := &recorder{replies: tt.replies}
			var xmlPath string
			var xmlData []byte
			rec.onCall = func(args []string) {
				if len(args) > 4 && args[0] == "/Create" {
					xmlPath = args[4]
					xmlData, _ = os.ReadFile(xmlPath)
				}
			}

			svc, err := New(Opts{Runner: rec, GOOS: tt.goos, Home: home, ConfigHome: filepath.Join(home, "xdg"), UID: 501,
				User: `PC\a`})
			require.NoError(t, err)

			spec := testSpec
			spec.LogDir = filepath.Join(home, "logs")
			if tt.spec != nil {
				spec = tt.spec(spec)
			}

			if tt.err != "" {
				err := svc.Install(context.Background(), spec)
				require.ErrorContains(t, err, tt.err)
				assert.Empty(t, rec.calls)
				assert.NoFileExists(t, svc.Location())
				assert.NoDirExists(t, spec.LogDir)
				return
			}

			require.NoError(t, svc.Install(context.Background(), spec))

			want := make([]string, 0, len(tt.want))
			for _, w := range tt.want {
				want = append(want, strings.NewReplacer("{home}", home, "{xml}", xmlPath).Replace(w))
			}
			assert.Equal(t, want, rec.calls)

			if tt.file != nil {
				data, err := os.ReadFile(tt.file(home))
				require.NoError(t, err)
				assert.Contains(t, string(data), "--max-runs")
			}

			if tt.goos == "windows" {
				require.Greater(t, len(xmlData), 2)
				assert.Equal(t, []byte{0xff, 0xfe}, xmlData[:2], "schtasks reads the task XML as UTF-16")
				assert.NoFileExists(t, xmlPath)
			}
		})
	}
}

func lineBreakHostDir(spec Spec) Spec {
	spec.Args = append([]string(nil), spec.Args...)
	spec.Args[4] = "/home/a\nExecStartPre=/bin/sh"
	return spec
}

func TestService_uninstall(t *testing.T) {
	tests := []struct {
		name      string
		goos      string
		installed bool
		replies   []reply
		want      []string
	}{
		{name: "launchd nothing installed", goos: "darwin", replies: []reply{{prefix: "launchctl print", fail: true}},
			want: []string{"launchctl print gui/501/io.desklet.host"}},
		{name: "launchd installed", goos: "darwin", installed: true,
			replies: []reply{{prefix: "launchctl print", times: 1}, {prefix: "launchctl print", fail: true}},
			want: []string{"launchctl print gui/501/io.desklet.host", "launchctl bootout gui/501/io.desklet.host",
				"launchctl print gui/501/io.desklet.host"}},
		{name: "systemd nothing installed", goos: "linux"},
		{name: "systemd installed", goos: "linux", installed: true, want: []string{
			"systemctl --user disable --now desklet-host.service",
			"systemctl --user daemon-reload",
		}},
		{name: "schtasks nothing installed", goos: "windows", replies: []reply{{prefix: "schtasks /Query", fail: true}},
			want: []string{"schtasks /Query /TN Desklet Host"}},
		{name: "schtasks installed", goos: "windows", installed: true, want: []string{
			"schtasks /Query /TN Desklet Host",
			"schtasks /End /TN Desklet Host",
			"schtasks /Delete /TN Desklet Host /F",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			rec := &recorder{replies: tt.replies}
			svc, err := New(Opts{Runner: rec, GOOS: tt.goos, Home: home, ConfigHome: filepath.Join(home, "xdg"), UID: 501,
				User: `PC\a`})
			require.NoError(t, err)

			if tt.installed && tt.goos != "windows" {
				require.NoError(t, writeFile(svc.Location(), []byte("x")))
			}

			require.NoError(t, svc.Uninstall(context.Background()))
			assert.Equal(t, tt.want, rec.calls)
			if tt.goos != "windows" {
				assert.NoFileExists(t, svc.Location())
			}
		})
	}
}

func TestService_state(t *testing.T) {
	tests := []struct {
		name      string
		goos      string
		replies   []reply
		installed bool
		running   bool
	}{
		{name: "launchd running", goos: "darwin", replies: []reply{{prefix: "launchctl print", out: "\tstate = running\n"}},
			installed: true, running: true},
		{name: "launchd not loaded", goos: "darwin", replies: []reply{{prefix: "launchctl print", fail: true}}, installed: true},
		{name: "systemd failed", goos: "linux", replies: []reply{
			{prefix: "systemctl --user is-enabled", out: "enabled\n"},
			{prefix: "systemctl --user is-active", out: "failed\n", fail: true},
		}, installed: true},
		{name: "systemd active", goos: "linux", replies: []reply{
			{prefix: "systemctl --user is-enabled", out: "enabled\n"},
			{prefix: "systemctl --user is-active", out: "active\n"},
		}, installed: true, running: true},
		{name: "schtasks ready", goos: "windows",
			replies: []reply{{prefix: "schtasks /Query", out: "\"\\Desklet Host\",\"N/A\",\"Ready\"\r\n"}}, installed: true},
		{name: "schtasks missing", goos: "windows", replies: []reply{{prefix: "schtasks /Query", fail: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			svc, err := New(Opts{Runner: &recorder{replies: tt.replies}, GOOS: tt.goos, Home: home, UID: 501, User: "a"})
			require.NoError(t, err)
			if tt.goos == "darwin" {
				require.NoError(t, writeFile(svc.Location(), []byte("x")))
			}

			installed, running, err := svc.State(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.installed, installed)
			assert.Equal(t, tt.running, running)
		})
	}
}

func TestService_pickExe(t *testing.T) {
	dir := t.TempDir()
	path := func(parts ...string) string { return filepath.Join(append([]string{dir}, parts...)...) }
	file := func(parts ...string) {
		require.NoError(t, writeFile(path(parts...), []byte("bin")))
	}
	link := func(target string, parts ...string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path(parts...)), 0o755))
		if err := os.Symlink(target, path(parts...)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	file("Cellar", "desklet", "0.4.0", "bin", "desklet")
	link(path("Cellar", "desklet", "0.4.0", "bin", "desklet"), "brew", "bin", "desklet")
	file("usr", "bin", "desklet")
	file("plain", "desklet")
	file("scoop", "apps", "desklet", "0.4.0", "desklet.exe")
	link(path("scoop", "apps", "desklet", "0.4.0"), "scoop", "apps", "desklet", "current")
	file("scoop", "shims", "desklet.exe")

	scoopCurrent := path("scoop", "apps", "desklet", "current", "desklet.exe")

	tests := []struct {
		name, exe, onPath, want string
	}{
		{"brew PATH link over the Cellar", path("Cellar", "desklet", "0.4.0", "bin", "desklet"),
			path("brew", "bin", "desklet"), path("brew", "bin", "desklet")},
		{"/usr/bin from a package", path("usr", "bin", "desklet"), path("usr", "bin", "desklet"), path("usr", "bin", "desklet")},
		{"plain directory not on PATH", path("plain", "desklet"), "", path("plain", "desklet")},
		{"scoop shim keeps current, not the version", scoopCurrent, path("scoop", "shims", "desklet.exe"), scoopCurrent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, pickExe(tt.exe, tt.onPath))
		})
	}
}
