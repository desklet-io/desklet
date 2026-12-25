//go:build darwin || linux

package sandbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSeatbeltProfile(t *testing.T) {
	plain := Policy{
		Work: "/p/proj", Folder: "/p/proj", GitDir: "/p/proj/.git",
		Read:              []string{"/p/proj", "/p/home", "/p/tmp", "/usr"},
		Write:             []string{"/p/proj", "/p/tmp", "/p/home"},
		DenyRead:          []string{"/p/cargo/credentials.toml"},
		DenyWrite:         []string{"/p/proj/.git", "/p/proj/.git/config", "/p/home/settings.json"},
		DenyWriteTrees:    []string{"/p/proj/.git/hooks", "/p/proj/.desklet"},
		DenyWritePatterns: []string{`^/p/proj/\.git/worktrees/[^/]+/gitdir$`},
		ImmutablePatterns: []string{`^/p/proj/\.git/objects/[0-9a-f][0-9a-f]$`},
		Home:              "/p/home", Temp: "/p/tmp",
		Proxy: Endpoint{Port: 4001}, Gateway: Endpoint{Port: 4002},
	}
	copied := plain
	copied.Work, copied.Worktree = "/p/proj/.desklet/worktrees/tsk_1", "/p/proj/.desklet/worktrees/tsk_1"
	copied.Write = []string{"/p/proj/.desklet/worktrees/tsk_1", "/p/proj/.git/objects", "/p/tmp"}
	copied.DenyRead = nil

	hidden := Policy{Read: []string{"/opt/homebrew"}, HideRead: []string{"/opt/homebrew/var", "/opt/homebrew/etc"},
		ReadAgain: []string{"/opt/homebrew/etc/gitconfig"}, DenyRead: []string{"/p/cargo/credentials.toml"}}
	odd := Policy{Read: []string{`/p/a "q" b`, `/p/(x)`}, Write: []string{`/p/a "q" b`}}

	const head = `(version 1)
(deny default)
(allow process-fork process-exec)
(allow process-info* (target same-sandbox))
(allow signal (target same-sandbox))
(allow sysctl-read file-read-metadata)
(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo"))
`
	const devices = `(literal "/") (literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom")`

	tests := []struct {
		name       string
		policy     Policy
		wantText   string
		wantParams []string
	}{
		{name: "plain folder", policy: plain,
			wantText: head +
				`(allow file-read* ` + devices + ` (subpath (param "R0")) (subpath (param "R1"))` +
				` (subpath (param "R2")) (subpath (param "R3")))
(deny file-read* (literal (param "DR0")))
(allow file-write* (literal "/dev/null") (subpath (param "W0")) (subpath (param "W1")) (subpath (param "W2")))
(allow file-ioctl (literal "/dev/null"))
(deny file-write* (subpath (param "DT0")) (subpath (param "DT1")))
(deny file-write* (literal (param "DW0")) (literal (param "DW1")) (literal (param "DW2")) (regex (param "DP0")))
(deny file-write-data file-write-mode file-write-unlink (regex (param "IP0")))
(deny file-write-create (require-all (subpath (param "GL0")) (vnode-type SYMLINK)))
(deny file-write-unlink (literal (param "DA0")) (literal (param "DA1")) (literal (param "DA2"))` +
				` (literal (param "DA3")) (literal (param "DA4")) (regex (param "DAP0")) (regex (param "DAP1")))
(allow network-outbound (remote ip (string-append "localhost:" (param "PROXY_PORT")))` +
				` (remote ip (string-append "localhost:" (param "GATEWAY_PORT"))))
`,
			wantParams: []string{"R0=/p/proj", "R1=/p/home", "R2=/p/tmp", "R3=/usr", "DR0=/p/cargo/credentials.toml",
				"W0=/p/proj", "W1=/p/tmp", "W2=/p/home", "DT0=/p/proj/.git/hooks", "DT1=/p/proj/.desklet",
				"DW0=/p/proj/.git", "DW1=/p/proj/.git/config", "DW2=/p/home/settings.json",
				`DP0=^/p/proj/\.git/worktrees/[^/]+/gitdir$`,
				`IP0=^/p/proj/\.git/objects/[0-9a-f][0-9a-f]$`,
				"GL0=/p/proj/.git",
				"DA0=/p/proj", "DA1=/p", "DA2=/", "DA3=/p/proj/.git", "DA4=/p/home",
				`DAP0=^/p/proj/\.git/worktrees(/[^/]+)?$`, `DAP1=^/p/proj/\.git/modules(/[^/]+(/modules/[^/]+)*)?$`,
				"PROXY_PORT=4001", "GATEWAY_PORT=4002"}},
		{name: "separate copy allows its worktree after the .desklet deny and closes hooks again after it", policy: copied,
			wantText: head +
				`(allow file-read* ` + devices + ` (subpath (param "R0")) (subpath (param "R1"))` +
				` (subpath (param "R2")) (subpath (param "R3")))
(allow file-write* (literal "/dev/null") (subpath (param "W0")) (subpath (param "W1")))
(allow file-ioctl (literal "/dev/null"))
(deny file-write* (subpath (param "DT0")) (subpath (param "DT1")))
(allow file-write* (subpath (param "WT0")))
(deny file-write* (subpath (param "DH0")))
(deny file-write* (literal (param "DW0")) (literal (param "DW1")) (literal (param "DW2")) (regex (param "DP0")))
(deny file-write-data file-write-mode file-write-unlink (regex (param "IP0")))
(deny file-write-create (require-all (subpath (param "GL0")) (vnode-type SYMLINK)))
(deny file-write-unlink (literal (param "DA0")) (literal (param "DA1")) (literal (param "DA2"))` +
				` (literal (param "DA3")) (literal (param "DA4")) (regex (param "DAP0")) (regex (param "DAP1")))
(allow network-outbound (remote ip (string-append "localhost:" (param "PROXY_PORT")))` +
				` (remote ip (string-append "localhost:" (param "GATEWAY_PORT"))))
`,
			wantParams: []string{"R0=/p/proj", "R1=/p/home", "R2=/p/tmp", "R3=/usr",
				"W0=/p/proj/.git/objects", "W1=/p/tmp", "DT0=/p/proj/.git/hooks", "DT1=/p/proj/.desklet",
				"WT0=/p/proj/.desklet/worktrees/tsk_1",
				"DH0=/p/proj/.git/hooks",
				"DW0=/p/proj/.git", "DW1=/p/proj/.git/config", "DW2=/p/home/settings.json",
				`DP0=^/p/proj/\.git/worktrees/[^/]+/gitdir$`,
				`IP0=^/p/proj/\.git/objects/[0-9a-f][0-9a-f]$`,
				"GL0=/p/proj/.git",
				"DA0=/p/proj", "DA1=/p", "DA2=/", "DA3=/p/proj/.git", "DA4=/p/home",
				`DAP0=^/p/proj/\.git/worktrees(/[^/]+)?$`, `DAP1=^/p/proj/\.git/modules(/[^/]+(/modules/[^/]+)*)?$`,
				"PROXY_PORT=4001", "GATEWAY_PORT=4002"}},
		{name: "hidden trees close after the read roots and reopen before the credential denies", policy: hidden,
			wantText: head +
				`(allow file-read* ` + devices + ` (subpath (param "R0")))
(deny file-read* (subpath (param "HR0")) (subpath (param "HR1")))
(allow file-read* (subpath (param "RA0")))
(deny file-read* (literal (param "DR0")))
(allow file-write* (literal "/dev/null"))
(allow file-ioctl (literal "/dev/null"))
`,
			wantParams: []string{"R0=/opt/homebrew", "HR0=/opt/homebrew/var", "HR1=/opt/homebrew/etc",
				"RA0=/opt/homebrew/etc/gitconfig", "DR0=/p/cargo/credentials.toml"}},
		{name: "paths with spaces and quotes stay out of the text, and empty lists emit no rule", policy: odd,
			wantText: head +
				`(allow file-read* ` + devices + ` (subpath (param "R0")) (subpath (param "R1")))
(allow file-write* (literal "/dev/null") (subpath (param "W0")))
(allow file-ioctl (literal "/dev/null"))
`,
			wantParams: []string{`R0=/p/a "q" b`, `R1=/p/(x)`, `W0=/p/a "q" b`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, params := SeatbeltProfile(tt.policy)
			assert.Equal(t, tt.wantText, text)
			assert.Equal(t, tt.wantParams, params)
		})
	}
}
