package folders

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	MaxFolders  = 50
	MaxPathSize = 1024

	ReasonRoot     = "the root of a disk"
	ReasonDrive    = "the root of a drive"
	ReasonHome     = "your home folder"
	ReasonSystem   = "a system folder"
	ReasonOwn      = "Desklet's own settings"
	ReasonSettings = "settings and keys of your programs"
	ReasonCloud    = "the root of a cloud drive"
	ReasonPrograms = "a folder your programs run from"
)

var (
	ErrTooManyFolders = fmt.Errorf("at most %d folders can be added", MaxFolders)
	ErrPathTooLong    = fmt.Errorf("the path is longer than %d bytes", MaxPathSize)
)

// OwnFolder is where agents that work only with the desks run
func OwnFolder(home string) string {
	return filepath.Join(home, "Desklet")
}

type RefusedError struct {
	Path    string
	Reason  string
	Overlap bool
}

func (e *RefusedError) Error() string {
	switch {
	case e.Reason == ReasonDrive:
		return fmt.Sprintf("cannot add %s: %s. Add a folder inside it instead", e.Path, e.Reason)
	case e.Overlap:
		return fmt.Sprintf("cannot add %s: %s. Use that folder, or remove it first with "+
			"`desklet host folder remove <path|label>`", e.Path, e.Reason)
	}
	return fmt.Sprintf("cannot add %s: %s. Add a project folder instead, for example `desklet host folder add ~/projects/my-app`",
		e.Path, e.Reason)
}

type Denied struct {
	Path   string
	Reason string
}

type Listed struct {
	Path  string
	Label string
}

type Rules struct {
	Home       string
	Deny       []Denied
	DenyTree   []Denied
	CloudRoots []string
	DriveRoots []string
	MountRoot  func(path string) bool
	AllowTree  []string
	Programs   []string
	CaseFold   bool
}

func DefaultRules(goos string, env func(string) string) Rules {
	r := Rules{CaseFold: goos == "darwin" || goos == "windows", AllowTree: allowedTrees(), MountRoot: mountRoot}

	switch goos {
	case "windows":
		r.Home = env("USERPROFILE")
		for _, k := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
			r.DenyTree = appendDenied(r.DenyTree, env(k), ReasonSystem)
		}
		if drive := env("SystemDrive"); drive != "" {
			r.Deny = append(r.Deny, Denied{Path: drive + `\Users`, Reason: ReasonSystem})
		}
		if local := env("LocalAppData"); local != "" {
			r.DenyTree = append(r.DenyTree, Denied{Path: filepath.Join(local, "Desklet"), Reason: ReasonOwn},
				Denied{Path: local, Reason: ReasonSettings})
		}
		r.DenyTree = appendDenied(r.DenyTree, env("AppData"), ReasonSettings)
	case "darwin":
		r.Home = env("HOME")
		for _, p := range []string{"/System", "/Library", "/Applications", "/usr", "/bin", "/sbin", "/etc", "/var",
			"/private", "/opt", "/cores"} {
			r.DenyTree = appendDenied(r.DenyTree, p, ReasonSystem)
		}
		r.Deny = append(r.Deny, Denied{Path: "/Volumes", Reason: ReasonSystem})
		r.DriveRoots = []string{"/Volumes/*"}
	default:
		r.Home = env("HOME")
		for _, p := range []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/opt", "/proc",
			"/root", "/run", "/sbin", "/snap", "/srv", "/sys", "/usr", "/var"} {
			r.DenyTree = appendDenied(r.DenyTree, p, ReasonSystem)
		}
		r.Deny = append(r.Deny, Denied{Path: "/media", Reason: ReasonSystem}, Denied{Path: "/mnt", Reason: ReasonSystem})
		r.DriveRoots = []string{"/media/*", "/media/*/*", "/mnt/*"}
	}

	if r.Home == "" {
		return r
	}

	if xdg := env("XDG_CONFIG_HOME"); xdg != "" {
		r.DenyTree = appendDenied(r.DenyTree, filepath.Join(xdg, "desklet"), ReasonOwn)
	}
	r.DenyTree = appendDenied(r.DenyTree, filepath.Join(r.Home, ".config", "desklet"), ReasonOwn)
	r.DenyTree = appendDenied(r.DenyTree, filepath.Join(r.Home, ".desklet"), ReasonOwn)

	r.CloudRoots = []string{filepath.Join(r.Home, "Dropbox"), filepath.Join(r.Home, "OneDrive*"),
		filepath.Join(r.Home, "Google Drive")}
	if goos == "darwin" {
		r.DenyTree = appendDenied(r.DenyTree, filepath.Join(r.Home, "Library"), ReasonSettings)
		r.CloudRoots = append(r.CloudRoots, filepath.Join(r.Home, "Library", "CloudStorage", "*"))
	}
	return r
}

func appendDenied(list []Denied, path, reason string) []Denied {
	if path == "" {
		return list
	}
	return append(list, Denied{Path: path, Reason: reason})
}

func (r Rules) Check(path string, listed []Listed) (string, error) {
	if len(path) > MaxPathSize {
		return "", ErrPathTooLong
	}
	if len(listed) >= MaxFolders {
		return "", ErrTooManyFolders
	}

	resolved, err := resolve(path)
	if err != nil {
		return "", err
	}
	if len(resolved) > MaxPathSize {
		return "", ErrPathTooLong
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("check folder: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", path)
	}

	if reason := r.refusal(resolved); reason != "" {
		return "", &RefusedError{Path: path, Reason: reason}
	}

	for _, l := range listed {
		other := ResolveLoose(l.Path)
		switch {
		case r.same(resolved, other):
			return "", fmt.Errorf("%s is already added as %s", path, l.Label)
		case r.inside(other, resolved):
			return "", &RefusedError{Path: path, Reason: "inside " + l.Label, Overlap: true}
		case r.inside(resolved, other):
			return "", &RefusedError{Path: path, Reason: "contains " + l.Label, Overlap: true}
		}
	}
	return resolved, nil
}

func (r Rules) refusal(p string) string {
	if filepath.Dir(p) == p {
		return ReasonRoot
	}

	insideHome := false
	if r.Home != "" {
		home := ResolveLoose(r.Home)
		if r.inside(p, home) {
			return ReasonHome
		}
		insideHome = r.inside(home, p)
	}

	for _, d := range r.DenyTree {
		if d.Reason == ReasonOwn && r.overlaps(ResolveLoose(d.Path), p) {
			return ReasonOwn
		}
	}

	if insideHome {
		rel, err := filepath.Rel(ResolveLoose(r.Home), p)
		if err == nil && strings.HasPrefix(rel, ".") {
			return ReasonSettings
		}
		if r.cloudRoot(p) {
			return ReasonCloud
		}
	}

	for _, d := range r.Deny {
		if r.same(ResolveLoose(d.Path), p) {
			return d.Reason
		}
	}

	if r.driveRoot(p) {
		return ReasonDrive
	}

	for _, e := range r.Programs {
		if r.inside(p, ResolveExisting(e)) {
			return ReasonPrograms
		}
	}

	if r.allowed(p) {
		return ""
	}

	for _, d := range r.DenyTree {
		if d.Reason == ReasonSystem && insideHome {
			continue
		}
		dp := ResolveLoose(d.Path)
		if r.inside(dp, p) || (d.Reason == ReasonSettings && r.inside(p, dp)) {
			return d.Reason
		}
	}
	return ""
}

func (r Rules) driveRoot(p string) bool {
	if r.MountRoot != nil && r.MountRoot(p) {
		return true
	}
	return r.matches(r.DriveRoots, p)
}

func (r Rules) cloudRoot(p string) bool {
	return r.matches(r.CloudRoots, p)
}

func (r Rules) matches(patterns []string, p string) bool {
	for _, pattern := range patterns {
		pattern = ResolveLoose(pattern)
		if !r.same(filepath.Dir(pattern), filepath.Dir(p)) {
			continue
		}
		if ok, _ := filepath.Match(r.fold(filepath.Base(pattern)), r.fold(filepath.Base(p))); ok {
			return true
		}
	}
	return false
}

func (r Rules) allowed(p string) bool {
	for _, a := range r.AllowTree {
		if r.inside(ResolveLoose(a), p) {
			return true
		}
	}
	return false
}

func (r Rules) fold(p string) string {
	if r.CaseFold {
		return strings.ToLower(p)
	}
	return p
}

func (r Rules) same(a, b string) bool {
	return r.fold(a) == r.fold(b)
}

func (r Rules) inside(parent, p string) bool {
	parent, p = r.fold(parent), r.fold(p)
	if parent == p {
		return true
	}
	if !strings.HasSuffix(parent, string(filepath.Separator)) {
		parent += string(filepath.Separator)
	}
	return strings.HasPrefix(p, parent)
}

func (r Rules) overlaps(a, b string) bool {
	return r.inside(a, b) || r.inside(b, a)
}

func resolve(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve folder: %w", err)
	}

	target, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist", path)
	}
	if err != nil {
		return "", fmt.Errorf("resolve folder: %w", err)
	}
	return longName(target), nil
}

func ResolveLoose(path string) string {
	if target, err := resolve(path); err == nil {
		return target
	}
	return filepath.Clean(path)
}

// a path that does not exist yet can be created later, so links in its existing ancestors still count
func ResolveExisting(p string) string {
	p = filepath.Clean(p)
	var tail []string
	for {
		if _, err := os.Lstat(p); err == nil {
			return filepath.Join(append([]string{ResolveLoose(p)}, tail...)...)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(append([]string{p}, tail...)...)
		}
		tail = append([]string{filepath.Base(p)}, tail...)
		p = parent
	}
}

func CheckDesklet(repo string) error {
	p := filepath.Join(repo, ".desklet")
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check %s: %w", p, err)
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a link: replace it with a folder", p)
	case !fi.IsDir():
		return fmt.Errorf("%s is not a folder", p)
	}
	return nil
}
