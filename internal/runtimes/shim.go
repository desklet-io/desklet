package runtimes

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	shimMark    = "# cmd-shim-target="
	shimMaxSize = 64 << 10
	modulesDir  = string(filepath.Separator) + "node_modules" + string(filepath.Separator)
)

// pnpm 11 and newer put a script on the PATH and keep the program elsewhere; the script's last line names it
func shimTarget(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, shimMaxSize))
	if err != nil || !strings.HasPrefix(string(data), "#!") {
		return ""
	}
	_, target, ok := strings.Cut(string(data), "\n"+shimMark)
	if !ok {
		return ""
	}
	target, _, _ = strings.Cut(target, "\n")

	target, err = filepath.EvalSymlinks(strings.TrimSpace(target))
	if err != nil || !filepath.IsAbs(target) {
		return ""
	}
	if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return ""
	}
	return target
}

func shimRoots(program string) []string {
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return nil
	}
	target := shimTarget(resolved)
	if target == "" {
		return nil
	}

	roots := []string{installRoot(target)}
	for i := 0; i < len(roots); i++ {
		for _, dep := range linkedPackages(roots[i]) {
			if !slices.Contains(roots, dep) {
				roots = append(roots, dep)
			}
		}
	}
	return roots
}

func linkedPackages(root string) []string {
	var out []string
	for _, pattern := range []string{"*", filepath.Join("@*", "*")} {
		entries, _ := filepath.Glob(filepath.Join(root, "node_modules", pattern))
		for _, entry := range entries {
			if info, err := os.Lstat(entry); err != nil || info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			resolved, err := filepath.EvalSymlinks(entry)
			if err != nil {
				continue
			}
			if before, _, ok := strings.Cut(resolved, modulesDir); ok {
				out = append(out, before)
			}
		}
	}
	return out
}
