package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/folders"
)

const maxHiddenPrograms = 8

type HiddenFolder struct {
	Add      string
	Entries  []string
	Programs []string
	Shim     bool
}

var (
	shimFolders     = [][2]string{{"mise", "shims"}, {".asdf", "shims"}, {".pyenv", "shims"}, {".volta", "bin"}}
	versionsFolders = [][2]string{{"mise", "installs"}, {".asdf", "installs"}, {".nvm", "versions"}, {".pyenv", "versions"}}
)

func Hidden(pathEnv string, roots []string, rules ReadListRules) []HiddenFolder {
	out := []HiddenFolder{}
	var seen []string
	for _, entry := range filepath.SplitList(pathEnv) {
		entry = filepath.Clean(entry)
		if !filepath.IsAbs(entry) || folders.OnWindowsDrive(entry) || containsPath(seen, entry) {
			continue
		}
		seen = append(seen, entry)
		if info, err := os.Stat(entry); err != nil || !info.IsDir() || Readable(roots, entry) {
			continue
		}

		shim := isShimFolder(entry)
		add := ""
		if !shim {
			add = folderToAdd(entry, rules)
		}

		i := -1
		if add != "" {
			i = slices.IndexFunc(out, func(h HiddenFolder) bool { return h.Add == add })
		}
		if i < 0 {
			out = append(out, HiddenFolder{Add: add, Shim: shim})
			i = len(out) - 1
		}
		out[i].Entries = append(out[i].Entries, entry)
	}

	for i := range out {
		all := Programs(out[i].Entries, nil)
		out[i].Programs = all
		if out[i].Add == "" {
			continue
		}

		runnable := Programs(out[i].Entries, append(slices.Clone(roots), out[i].Add))
		if len(runnable) > 0 || len(all) == 0 {
			out[i].Programs = runnable
		} else {
			out[i].Add = ""
		}
	}
	return out
}

func ReadAddCommand(home, hostDir, folder string) string {
	cmd := "desklet host "
	if hostDir != "" {
		cmd += "--host-dir " + shellPath(display.ReportPath(home, hostDir)) + " "
	}
	return cmd + "protection read add " + shellPath(display.ReportPath(home, folder))
}

func isShimFolder(entry string) bool {
	parent, base := filepath.Base(filepath.Dir(entry)), filepath.Base(entry)
	return slices.ContainsFunc(shimFolders, func(s [2]string) bool { return s[0] == parent && s[1] == base })
}

func folderToAdd(entry string, rules ReadListRules) string {
	var candidates []string
	if root := versionsRoot(entry); root != "" {
		candidates = append(candidates, root)
	}
	candidates = append(candidates, entry)

	for _, c := range candidates {
		if _, err := rules.Check(c); err == nil {
			return c
		}
	}
	return ""
}

func versionsRoot(entry string) string {
	parts := strings.Split(filepath.ToSlash(entry), "/")
	for i := 1; i < len(parts)-1; i++ {
		pair := [2]string{parts[i-1], parts[i]}
		if slices.Contains(versionsFolders, pair) {
			return filepath.FromSlash(strings.Join(parts[:i+1], "/"))
		}
	}
	return ""
}

func Programs(entries, reach []string) []string {
	var names []string
	for _, entry := range entries {
		files, err := os.ReadDir(entry)
		if err != nil {
			continue
		}
		for _, f := range files {
			path := filepath.Join(entry, f.Name())
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
				continue
			}
			if reach != nil && !Readable(reach, path) {
				continue
			}
			if name := display.OneLine(f.Name()); !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}

	slices.Sort(names)
	if len(names) > maxHiddenPrograms {
		names = append(names[:maxHiddenPrograms], "…")
	}
	return names
}

func shellPath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return "~/" + shellWord(rest)
	}
	return shellWord(p)
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safeShellRune(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func safeShellRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@,%=", r)
}
