package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

var branchPattern = regexp.MustCompile(`^desklet/[A-Za-z0-9_-]+$`)

type Endpoint struct {
	Port   int
	Socket string
}

type Link struct {
	Path   string
	Target string
}

type Policy struct {
	Work     string
	Folder   string
	Worktree string
	GitDir   string
	// existing module and worktree git dirs and their parents below GitDir, parents first
	GitMetaDirs []string
	Configs     []string

	Read  []string
	Write []string

	HideRead  []string
	ReadAgain []string

	DenyRead          []string
	DenyWrite         []string
	DenyWriteTrees    []string
	DenyWritePatterns []string
	// loose objects and fan-out folders: Seatbelt only, bwrap has no regex binds
	ImmutablePatterns []string

	Home  string
	Owned []string
	Temp  string
	Links []Link

	Proxy   Endpoint
	Gateway Endpoint
	Exe     string
	Control bool

	TmpfsSize uint64
}

type LinkError struct{ Path string }

func (e *LinkError) Error() string {
	return fmt.Sprintf("%s is a link: delete the link (not the folder it points to) and start the task again", e.Path)
}

type PolicyOpts struct {
	Folder   string
	Worktree string
	Branch   string
	Home     string
	Owned    []string
	Temp     string
	Installs []string
	ReadList []string
	System   []string
	Hidden   []string
	Reopened []string
	Configs  []string
	Proxy    Endpoint
	Gateway  Endpoint
	Exe      string
	Control  bool
}

func NewPolicy(o PolicyOpts) (Policy, error) {
	if o.Folder == "" || o.Home == "" || o.Temp == "" {
		return Policy{}, errors.New("sandbox policy: the folder, the home and the temp dir are required")
	}

	folder := resolve(o.Folder)
	git := filepath.Join(folder, ".git")
	p := Policy{
		Work: folder, Folder: folder, GitDir: git,
		Home: resolve(o.Home), Temp: resolve(o.Temp),
		Proxy: o.Proxy, Gateway: o.Gateway, Control: o.Control, TmpfsSize: tmpfsSize(),
	}
	if o.Exe != "" {
		p.Exe = resolve(o.Exe)
	}

	if o.Worktree == "" {
		p.Read = []string{folder}
		p.Write = []string{folder}
	} else if err := p.copyAccess(o.Worktree, o.Branch); err != nil {
		return Policy{}, err
	}

	for _, path := range o.Installs {
		p.Read = appendUnique(p.Read, resolve(path))
	}
	p.Read = appendUnique(p.Read, p.Home, p.Temp)
	p.Write = appendUnique(p.Write, p.Temp, p.Home)

	for _, path := range o.ReadList {
		path = resolve(path)
		p.Read = appendUnique(p.Read, path)

		creds, err := CredentialFiles(path)
		if err != nil {
			return Policy{}, err
		}
		p.DenyRead = appendUnique(p.DenyRead, creds...)
	}
	for _, path := range o.System {
		if target, err := os.Readlink(path); err == nil {
			p.Links = append(p.Links, Link{Path: path, Target: target})
		}
		p.Read = appendUnique(p.Read, resolve(path))
	}
	p.hide(o)

	for _, path := range o.Configs {
		if insideFold(folder, resolve(path)) {
			p.Configs = appendUnique(p.Configs, filepath.Clean(path))
		}
	}
	if p.Worktree != "" {
		for _, path := range p.Configs {
			p.Read = appendUnique(p.Read, resolve(path))
		}
	}

	for _, name := range o.Owned {
		if !filepath.IsLocal(name) {
			return Policy{}, fmt.Errorf("sandbox policy: the owned file %s is outside the home", name)
		}
		p.Owned = append(p.Owned, filepath.Join(p.Home, name))
	}

	if info, err := os.Lstat(p.GitDir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return Policy{}, &LinkError{Path: p.GitDir}
	}

	dirs, err := gitMetaDirs(p.GitDir)
	if err != nil {
		return Policy{}, err
	}
	p.GitMetaDirs = dirs

	if err := checkDesklet(filepath.Join(folder, ".desklet")); err != nil {
		return Policy{}, err
	}

	if err := p.deny(); err != nil {
		return Policy{}, err
	}
	if err := p.checkTrees(); err != nil {
		return Policy{}, err
	}
	return p, nil
}

func (p *Policy) hide(o PolicyOpts) {
	for _, path := range o.Hidden {
		p.HideRead = appendUnique(p.HideRead, resolve(path))
	}
	for _, path := range o.Reopened {
		p.ReadAgain = appendUnique(p.ReadAgain, resolve(path))
	}

	for _, path := range append(slices.Clone(o.Installs), o.ReadList...) {
		path = resolve(path)
		if slices.ContainsFunc(p.HideRead, func(h string) bool { return insideFold(h, path) }) {
			p.ReadAgain = appendUnique(p.ReadAgain, path)
		}
	}
}

func checkDesklet(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("sandbox policy: stat %s: %w", path, err)
	case info.Mode()&fs.ModeSymlink != 0:
		return &LinkError{Path: path}
	case !info.IsDir():
		return fmt.Errorf("sandbox policy: %s is not a folder", path)
	}
	return nil
}

func (p Policy) checkTrees() error {
	desklet := filepath.Join(p.Folder, ".desklet")
	for _, t := range p.DenyWriteTrees {
		for _, w := range p.Write {
			if p.Worktree != "" && samePath(w, p.Worktree) && samePath(t, desklet) {
				continue
			}
			if insideFold(t, w) {
				return fmt.Errorf("sandbox policy: %s would cover %s", t, w)
			}
		}
	}
	return nil
}

func gitMetaDirs(gitDir string) ([]string, error) {
	var dirs []string
	add := func(dir string) {
		for d := dir; d != gitDir; d = filepath.Dir(d) {
			dirs = appendUnique(dirs, d)
		}
	}

	worktrees, err := subdirs(filepath.Join(gitDir, "worktrees"))
	if err != nil {
		return nil, err
	}
	for _, d := range worktrees {
		add(d)
	}

	var walk func(dir string) error
	walk = func(dir string) error {
		children, err := subdirs(dir)
		if err != nil {
			return err
		}
		for _, c := range children {
			next := c
			if _, err := os.Lstat(filepath.Join(c, "config")); err == nil {
				add(c)
				next = filepath.Join(c, "modules")
			}
			if err := walk(next); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(filepath.Join(gitDir, "modules")); err != nil {
		return nil, err
	}

	slices.Sort(dirs)
	return dirs, nil
}

func subdirs(dir string) ([]string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox policy: stat %s: %w", dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, &LinkError{Path: dir}
	}

	entries, err := os.ReadDir(dir)
	if errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox policy: list %s: %w", dir, err)
	}

	var out []string
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 {
			return nil, &LinkError{Path: filepath.Join(dir, e.Name())}
		}
		if e.IsDir() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

func SystemRoots(goos, developerDir string) []string {
	if goos != "darwin" {
		return []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc", "/opt", "/nix/store"}
	}

	roots := []string{"/usr", "/bin", "/System", "/private/etc", "/private/var/db/timezone", "/opt/homebrew"}
	app, _, ok := strings.Cut(developerDir, ".app/")
	if !ok {
		return append(roots, "/Library/Developer/CommandLineTools")
	}
	return append(roots, app+".app", "/private/var/db/xcode_select_link", "/Library/Preferences/com.apple.dt.Xcode.plist")
}

func SystemHidden(goos string) (hidden, reopened []string) {
	if goos != "darwin" {
		return nil, nil
	}

	for _, prefix := range []string{"/opt/homebrew", "/usr/local"} {
		etc := filepath.Join(prefix, "etc")
		hidden = append(hidden, filepath.Join(prefix, "var"), etc)
		reopened = append(reopened, filepath.Join(etc, "ca-certificates"), filepath.Join(etc, "gitconfig"))
		ssl, _ := filepath.Glob(filepath.Join(etc, "openssl@*"))
		reopened = append(reopened, ssl...)
	}
	return hidden, reopened
}

func (p *Policy) copyAccess(worktree, branch string) error {
	wt := resolve(worktree)
	if !samePath(filepath.Dir(wt), filepath.Join(p.Folder, ".desklet", "worktrees")) {
		return fmt.Errorf("sandbox policy: the copy %s is not in the folder's copies", worktree)
	}
	if !branchPattern.MatchString(branch) {
		return fmt.Errorf("sandbox policy: bad copy branch %q", branch)
	}

	ref := filepath.Join(p.GitDir, "refs", "heads", filepath.FromSlash(branch))
	log := filepath.Join(p.GitDir, "logs", "refs", "heads", filepath.FromSlash(branch))

	p.Work, p.Worktree = wt, wt
	p.Read = []string{wt, p.GitDir}
	p.Write = []string{
		wt,
		filepath.Join(p.GitDir, "objects"),
		ref, ref + ".lock",
		log, log + ".lock",
		filepath.Join(p.GitDir, "worktrees", filepath.Base(wt)),
	}
	return nil
}

func (p *Policy) deny() error {
	literals := []string{
		p.GitDir,
		filepath.Join(p.GitDir, "config"),
		filepath.Join(p.GitDir, "config.worktree"),
		filepath.Join(p.GitDir, "commondir"),
		filepath.Join(p.GitDir, "shallow"),
	}
	literals = append(literals, rootHeads(*p)...)
	if p.Worktree != "" {
		literals = append(literals, filepath.Join(p.Worktree, ".git"))
	}
	literals = append(literals, p.Owned...)
	literals = append(literals, p.Configs...)
	for _, path := range literals {
		p.DenyWrite = appendUnique(p.DenyWrite, resolveEntry(path)...)
	}

	trees := []string{filepath.Join(p.GitDir, "hooks"), filepath.Join(p.GitDir, "info"), filepath.Join(p.Folder, ".desklet")}
	for _, path := range trees {
		p.DenyWriteTrees = appendUnique(p.DenyWriteTrees, resolveEntry(path)...)
	}

	git := regexp.QuoteMeta(filepath.ToSlash(p.GitDir))
	p.DenyWritePatterns = []string{
		"^" + git + `/worktrees/[^/]+/(config\.worktree|commondir|gitdir)$`,
		"^" + git + `/modules/.+/(hooks(/.*)?|config)$`,
	}

	packs, err := objectStoreDenies(p.GitDir)
	if err != nil {
		return err
	}
	p.DenyWrite = appendUnique(p.DenyWrite, packs...)
	p.DenyWriteTrees = appendUnique(p.DenyWriteTrees, resolveEntry(filepath.Join(p.GitDir, "objects", "info"))...)

	objects := regexp.QuoteMeta(filepath.ToSlash(resolve(filepath.Join(p.GitDir, "objects"))))
	// Seatbelt regexes have no {n} counts
	hex := func(n int) string { return strings.Repeat("[0-9a-f]", n) }
	p.ImmutablePatterns = []string{
		"^" + objects + "/" + hex(2) + "$",
		"^" + objects + "/" + hex(2) + "/(" + hex(38) + "|" + hex(62) + ")$",
	}
	return nil
}

const maxPackDenies = 500

// with HEAD, objects and refs at its root git takes a folder whose .git is broken for a bare repository with its config
func rootHeads(p Policy) []string {
	heads := []string{filepath.Join(p.Folder, "HEAD")}
	if p.Worktree != "" {
		heads = append(heads, filepath.Join(p.Worktree, "HEAD"))
	}
	return heads
}

func objectStoreDenies(gitDir string) (files []string, err error) {
	dir := resolve(filepath.Join(gitDir, "objects", "pack"))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox policy: list %s: %w", dir, err)
	}

	for _, e := range entries {
		if e.Type().IsRegular() {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	// past the cap the end-of-run store check still catches forged packs
	if len(files) > maxPackDenies {
		return nil, nil
	}
	return files, nil
}
