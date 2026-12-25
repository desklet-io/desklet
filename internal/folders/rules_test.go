package folders

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRules_Check(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	home := filepath.Join(base, "home")
	sys := filepath.Join(base, "sys")
	own := filepath.Join(base, "outer", "own")
	settings := filepath.Join(base, "dots", "config")
	for _, d := range []string{"home/proj/sub", "home/.ssh", "home/Dropbox/proj", "home/OneDrive - Acme",
		"sys/x", "sys/allowed", "outer/own/x", "dots/config/allowed", "other/a/b", "vol",
		"drives/usb/proj", "mounted/proj", "tools/bin", "tools/beside"} {
		require.NoError(t, os.MkdirAll(filepath.Join(base, d), 0o700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(base, "file"), nil, 0o600))
	symlinkErr := os.Symlink(filepath.Join(sys, "x"), filepath.Join(home, "link"))

	rules := Rules{
		Home: home,
		Deny: []Denied{{Path: filepath.Join(base, "vol"), Reason: ReasonSystem}},
		DenyTree: []Denied{{Path: sys, Reason: ReasonSystem}, {Path: own, Reason: ReasonOwn},
			{Path: settings, Reason: ReasonSettings}},
		CloudRoots: []string{filepath.Join(home, "Dropbox"), filepath.Join(home, "OneDrive*")},
		DriveRoots: []string{filepath.Join(base, "drives", "*")},
		MountRoot:  func(p string) bool { return p == filepath.Join(base, "mounted") },
		AllowTree:  []string{filepath.Join(sys, "allowed"), filepath.Join(settings, "allowed")},
	}
	withPrograms := rules
	withPrograms.Programs = []string{filepath.Join(base, "tools", "bin")}
	folded := rules
	folded.CaseFold = true
	folded.DenyTree = []Denied{{Path: strings.ToUpper(sys), Reason: ReasonSystem}}

	listed := []Listed{{Path: filepath.Join(base, "other", "a"), Label: "landing"}}
	many := make([]Listed, MaxFolders)

	tests := []struct {
		name   string
		rules  Rules
		path   string
		listed []Listed
		reason string
		err    string
	}{
		{name: "project", rules: rules, path: filepath.Join(home, "proj")},
		{name: "inside a cloud drive", rules: rules, path: filepath.Join(home, "Dropbox", "proj")},
		{name: "allowed tree", rules: rules, path: filepath.Join(sys, "allowed")},
		{name: "allowed tree in program settings", rules: rules, path: filepath.Join(settings, "allowed")},
		{name: "root", rules: rules, path: string(filepath.Separator), reason: ReasonRoot},
		{name: "home", rules: rules, path: home, reason: ReasonHome},
		{name: "contains home", rules: rules, path: base, reason: ReasonHome},
		{name: "dot folder", rules: rules, path: filepath.Join(home, ".ssh"), reason: ReasonSettings},
		{name: "system tree", rules: rules, path: filepath.Join(sys, "x"), reason: ReasonSystem},
		{name: "system exact", rules: rules, path: filepath.Join(base, "vol"), reason: ReasonSystem},
		{name: "own settings", rules: rules, path: filepath.Join(own, "x"), reason: ReasonOwn},
		{name: "contains own settings", rules: rules, path: filepath.Join(base, "outer"), reason: ReasonOwn},
		{name: "contains program settings", rules: rules, path: filepath.Join(base, "dots"), reason: ReasonSettings},
		{name: "cloud root", rules: rules, path: filepath.Join(home, "Dropbox"), reason: ReasonCloud},
		{name: "cloud root by pattern", rules: rules, path: filepath.Join(home, "OneDrive - Acme"), reason: ReasonCloud},
		{name: "drive by pattern", rules: rules, path: filepath.Join(base, "drives", "usb"), reason: ReasonDrive},
		{name: "inside a drive", rules: rules, path: filepath.Join(base, "drives", "usb", "proj")},
		{name: "mount root", rules: rules, path: filepath.Join(base, "mounted"), reason: ReasonDrive},
		{name: "inside a mount", rules: rules, path: filepath.Join(base, "mounted", "proj")},
		{name: "contains a program folder", rules: withPrograms, path: filepath.Join(base, "tools"), reason: ReasonPrograms},
		{name: "is a program folder", rules: withPrograms, path: filepath.Join(base, "tools", "bin"),
			reason: ReasonPrograms},
		{name: "beside a program folder", rules: withPrograms, path: filepath.Join(base, "tools", "beside")},
		{name: "symlink resolved", rules: rules, path: filepath.Join(home, "link"), reason: ReasonSystem},
		{name: "mixed case folded", rules: folded, path: filepath.Join(sys, "x"), reason: ReasonSystem},
		{name: "mixed case not folded", rules: Rules{Home: home, DenyTree: folded.DenyTree}, path: filepath.Join(sys, "x")},
		{name: "inside listed", rules: rules, path: filepath.Join(base, "other", "a", "b"), listed: listed,
			reason: "inside landing"},
		{name: "contains listed", rules: rules, path: filepath.Join(base, "other"), listed: listed,
			reason: "contains landing"},
		{name: "already listed", rules: rules, path: filepath.Join(base, "other", "a"), listed: listed,
			err: "already added as landing"},
		{name: "too many", rules: rules, path: filepath.Join(home, "proj"), listed: many, err: ErrTooManyFolders.Error()},
		{name: "too long", rules: rules, path: filepath.Join(home, strings.Repeat("a", MaxPathSize)),
			err: ErrPathTooLong.Error()},
		{name: "missing", rules: rules, path: filepath.Join(home, "nope"), err: "does not exist"},
		{name: "a file", rules: rules, path: filepath.Join(base, "file"), err: "is not a folder"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "symlink resolved" && symlinkErr != nil {
				t.Skipf("no symlinks: %v", symlinkErr)
			}
			if tc.name == "mixed case not folded" && runtime.GOOS == "windows" {
				t.Skip("windows resolves an existing path to its own case")
			}

			got, err := tc.rules.Check(tc.path, tc.listed)

			switch {
			case tc.reason != "":
				var refused *RefusedError
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, tc.reason, refused.Reason)
				hint := "Add a project folder instead"
				switch {
				case tc.reason == ReasonDrive:
					hint = "Add a folder inside it instead"
				case tc.listed != nil:
					hint = "Use that folder, or remove it first with `desklet host folder remove <path|label>`"
				}
				assert.Contains(t, err.Error(), hint)
			case tc.err != "":
				require.ErrorContains(t, err, tc.err)
			default:
				require.NoError(t, err)
				assert.Equal(t, tc.path, got)
			}
		})
	}
}

func TestDefaultRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the unix system folders")
	}

	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for _, d := range []string{"proj", ".config/desklet", ".desklet/host"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, d), 0o700))
	}

	env := func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}
	rules := DefaultRules(runtime.GOOS, env)

	tests := []struct {
		path   string
		reason string
	}{
		{path: filepath.Join(home, "proj")},
		{path: "/usr", reason: ReasonSystem},
		{path: "/etc", reason: ReasonSystem},
		{path: home, reason: ReasonHome},
		{path: filepath.Join(home, ".desklet", "host"), reason: ReasonOwn},
		{path: filepath.Join(home, ".config", "desklet"), reason: ReasonOwn},
		{path: "/dev", reason: ReasonDrive},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s %s", tc.path, tc.reason), func(t *testing.T) {
			_, err := rules.Check(tc.path, nil)
			if tc.reason == "" {
				require.NoError(t, err)
				return
			}

			var refused *RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tc.reason, refused.Reason)
		})
	}
}
