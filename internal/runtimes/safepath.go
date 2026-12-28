package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func SafePath(path string, unsafe []string) (kept string, dropped []string) {
	roots := make([]string, 0, len(unsafe))
	for _, u := range unsafe {
		if u != "" {
			roots = append(roots, foldPath(folders.ResolveExisting(u)))
		}
	}

	var keep []string
	for _, entry := range filepath.SplitList(path) {
		if entry == "" || !filepath.IsAbs(entry) || insideAny(foldPath(folders.ResolveExisting(entry)), roots) {
			dropped = append(dropped, entry)
			continue
		}
		keep = append(keep, entry)
	}
	return strings.Join(keep, string(os.PathListSeparator)), dropped
}

func AgentWritable(dir *hoststate.Dir) ([]string, error) {
	roots := []string{dir.Root()}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, folders.OwnFolder(home))
	}

	cfg, err := dir.LoadConfig()
	if err != nil {
		return roots, err
	}

	for _, f := range cfg.Folders {
		roots = append(roots, f.Path)
	}
	return roots, nil
}

func SafeEnv(env, unsafe []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if name == "PATH" || runtime.GOOS == "windows" && strings.EqualFold(name, "PATH") {
			kept, _ := SafePath(value, unsafe)
			kv = name + "=" + kept
		}
		out = append(out, kv)
	}
	return out
}

func foldPath(p string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func insideAny(p string, roots []string) bool {
	for _, root := range roots {
		if p == root || strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
