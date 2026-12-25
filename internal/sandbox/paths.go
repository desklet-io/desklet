package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	ReasonWide        = "too wide"
	ReasonCredentials = "keys and credentials" //nolint:gosec // a reason shown to the person, not a secret
	ReasonAgents      = "your own agent settings"
	ReasonOwn         = "Desklet's own settings"
)

var credentialNames = map[string]bool{
	"credentials.toml":  true,
	"credentials":       true,
	".npmrc":            true,
	".pypirc":           true,
	".git-credentials":  true,
	".netrc":            true,
	"gradle.properties": true,
	"settings.xml":      true,
	".yarnrc.yml":       true,
}

type RefusedError struct {
	Path   string
	Reason string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("cannot add %s to the read list: %s", e.Path, e.Reason)
}

type ReadListRules struct {
	Home        string
	Credentials []string
	Agents      []string
	Own         []string
	CaseFold    bool
}

func DefaultReadListRules(goos, home string, own ...string) ReadListRules {
	in := func(rel ...string) []string {
		out := make([]string, 0, len(rel))
		for _, r := range rel {
			out = append(out, filepath.Join(home, filepath.FromSlash(r)))
		}
		return out
	}

	return ReadListRules{
		Home: home,
		Credentials: in(".ssh", ".gnupg", ".aws", ".azure", ".config/gcloud", ".config/gh", ".kube", ".docker",
			".password-store", ".local/share/keyrings", "Library/Keychains", "Library/Cookies"),
		Agents:   in(".claude", ".codex", ".gemini"),
		Own:      own,
		CaseFold: goos == "darwin" || goos == "windows",
	}
}

func (r ReadListRules) Check(path string) (string, error) {
	if path == "~" {
		path = r.Home
	} else if rest, ok := strings.CutPrefix(filepath.ToSlash(path), "~/"); ok {
		path = filepath.Join(r.Home, filepath.FromSlash(rest))
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s is not an absolute path", path)
	}

	p := resolve(path)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("check read path: %w", err)
	}

	if reason := r.refusal(p); reason != "" {
		return "", &RefusedError{Path: path, Reason: reason}
	}
	return p, nil
}

func (r ReadListRules) Refusal(path string) string {
	return r.refusal(resolve(path))
}

func (r ReadListRules) refusal(p string) string {
	if r.Home != "" && r.inside(p, resolve(r.Home)) {
		return ReasonWide
	}

	groups := []struct {
		paths  []string
		reason string
	}{{r.Own, ReasonOwn}, {r.Credentials, ReasonCredentials}, {r.Agents, ReasonAgents}}
	for _, g := range groups {
		for _, d := range g.paths {
			d = resolve(d)
			if r.inside(d, p) || r.inside(p, d) {
				return g.reason
			}
		}
	}
	return ""
}

func (r ReadListRules) inside(parent, p string) bool {
	if r.CaseFold {
		parent, p = strings.ToLower(parent), strings.ToLower(p)
	}
	return inside(parent, p)
}

func CredentialName(name string) bool {
	return credentialNames[strings.ToLower(name)]
}

func CredentialFiles(path string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(resolve(path), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if CredentialName(d.Name()) && !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list credential files in %s: %w", path, err)
	}
	return found, nil
}

func Readable(roots []string, path string) bool {
	p := resolve(path)
	return slices.ContainsFunc(roots, func(root string) bool {
		return insideFold(resolve(root), p)
	})
}

func resolve(path string) string {
	path = filepath.Clean(path)
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}

	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}

func resolveEntry(path string) []string {
	path = filepath.Clean(path)
	entry := filepath.Join(resolve(filepath.Dir(path)), filepath.Base(path))
	if target := resolve(path); target != entry {
		return []string{entry, target}
	}
	return []string{entry}
}

func inside(parent, p string) bool {
	if parent == p {
		return true
	}
	if !strings.HasSuffix(parent, string(filepath.Separator)) {
		parent += string(filepath.Separator)
	}
	return strings.HasPrefix(p, parent)
}

func caseFold() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

func insideAny(parents []string, p string) bool {
	for _, parent := range parents {
		if inside(parent, p) {
			return true
		}
	}
	return false
}

func nestedIn(list []string, path string) bool {
	for _, s := range list {
		if !samePath(s, path) && inside(s, path) {
			return true
		}
	}
	return false
}

func appendUnique(list []string, paths ...string) []string {
	for _, path := range paths {
		if !containsPath(list, path) {
			list = append(list, path)
		}
	}
	return list
}

func containsPath(list []string, path string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return samePath(s, path) })
}

func insideFold(parent, p string) bool {
	if caseFold() {
		return inside(strings.ToLower(parent), strings.ToLower(p))
	}
	return inside(parent, p)
}

func samePath(a, b string) bool {
	if caseFold() {
		return strings.EqualFold(a, b)
	}
	return a == b
}
