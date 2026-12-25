package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
)

const (
	runDir     = "/run/desklet"
	runProxy   = runDir + "/proxy.sock"
	runGateway = runDir + "/gateway.sock"
	runExe     = runDir + "/desklet"
)

var bwrapBase = []string{
	"--die-with-parent", "--new-session", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
	"--unshare-net", "--unshare-cgroup-try",
}

func BwrapArgs(p Policy, argv []string) ([]string, error) {
	if p.Exe == "" {
		return nil, errors.New("bwrap: the desklet binary is required")
	}
	if len(argv) == 0 {
		return nil, errors.New("bwrap: no command")
	}

	args := append([]string{}, bwrapBase...)
	for _, l := range p.Links {
		args = append(args, "--symlink", l.Target, l.Path)
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev")
	args = append(args, p.tmpfsArgs()...)
	args = append(args, p.readBinds()...)
	args = append(args, p.hiddenArgs()...)

	writeArgs, writes, inTrees := p.writeBinds()
	args = append(args, writeArgs...)

	gitFile := p.gitFile()
	writable := append(slices.Clone(writes), inTrees...)
	args = append(args, p.gitBinds(writes, writable, gitFile)...)

	denyArgs, err := p.denyBinds(inTrees, writable, gitFile)
	if err != nil {
		return nil, err
	}
	args = append(args, denyArgs...)

	socketArgs, listens := p.socketBinds()
	args = append(args, socketArgs...)

	args = append(args, "--ro-bind", p.Exe, runExe, "--remount-ro", "/", "--chdir", p.Work,
		"--", runExe, "host", "sandbox-init")
	return append(args, BridgeArgs(listens, argv)...), nil
}

func (p Policy) readBinds() []string {
	var args []string
	for _, r := range p.Read {
		if !containsPath(p.Write, r) && !nestedIn(p.Read, r) {
			args = append(args, "--ro-bind-try", r, r)
		}
	}
	return args
}

func (p Policy) writeBinds() (args, writes, inTrees []string) {
	for _, w := range p.Write {
		w = p.refDir(w)
		if insideAny(p.DenyWriteTrees, w) {
			inTrees = appendUnique(inTrees, w)
		} else {
			writes = appendUnique(writes, w)
		}
	}
	for _, w := range writes {
		args = append(args, "--bind-try", w, w)
	}

	closed := p.closedTrees(inTrees)
	for _, t := range p.DenyWriteTrees {
		if p.visible(t) && !slices.Contains(closed, t) {
			args = append(args, "--ro-bind-try", t, t)
		}
	}
	for _, w := range inTrees {
		args = append(args, "--bind-try", w, w)
	}
	return args, writes, inTrees
}

func (p Policy) denyBinds(inTrees, writable []string, gitFile bool) ([]string, error) {
	var args []string
	for _, t := range p.closedTrees(inTrees) {
		if p.visible(t) {
			args = append(args, "--ro-bind-try", t, t)
		}
	}

	var denied []string
	if !gitFile {
		var err error
		if denied, err = p.deniedGitFiles(); err != nil {
			return nil, err
		}
	}
	for _, d := range append(denied, p.DenyWrite...) {
		if !samePath(d, p.GitDir) && insideAny(writable, d) {
			args = append(args, "--ro-bind-try", d, d)
		}
	}

	for _, f := range p.DenyRead {
		args = append(args, "--ro-bind", "/dev/null", f)
	}
	return args, nil
}

func (p Policy) socketBinds() ([]string, []Listen) {
	var args []string
	var listens []Listen
	for _, e := range []struct {
		ep   Endpoint
		path string
	}{{p.Proxy, runProxy}, {p.Gateway, runGateway}} {
		if e.ep.Socket != "" && e.ep.Port > 0 {
			args = append(args, "--ro-bind", e.ep.Socket, e.path)
			listens = append(listens, Listen{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ep.Port)), Socket: e.path})
		}
	}
	return args, listens
}

func (p Policy) hiddenArgs() []string {
	var args []string
	for _, h := range p.HideRead {
		if info, err := os.Stat(h); err != nil || !info.IsDir() || !insideAny(p.Read, h) {
			continue
		}

		args = append(args, "--tmpfs", h)
		for _, r := range p.ReadAgain {
			if inside(h, r) {
				args = append(args, "--ro-bind-try", r, r)
			}
		}
		args = append(args, "--remount-ro", h)
	}
	return args
}

// bwrap cannot size the /dev it makes, so /dev is read-only and its only writable place is a sized /dev/shm
func (p Policy) tmpfsArgs() []string {
	if p.TmpfsSize == 0 {
		return []string{"--tmpfs", "/tmp", "--tmpfs", "/run"}
	}

	size := strconv.FormatUint(p.TmpfsSize, 10)
	var args []string
	for _, dir := range []string{"/dev/shm", "/tmp", "/run"} {
		args = append(args, "--size", size, "--tmpfs", dir)
	}
	return append(args, "--remount-ro", "/dev")
}

// a mount point cannot be renamed or removed, so the self-binds keep .git and its folders in place
func (p Policy) gitBinds(writes, writable []string, gitFile bool) []string {
	var args []string
	if insideAny(writable, p.GitDir) {
		bind := "--bind-try"
		if gitFile {
			bind = "--ro-bind-try"
		}
		args = append(args, bind, p.GitDir, p.GitDir)
	}
	for _, d := range p.GitMetaDirs {
		if insideAny(writable, d) {
			args = append(args, "--bind-try", d, d)
		}
	}
	if gitFile {
		return args
	}

	for _, d := range []string{filepath.Join(p.GitDir, "objects"), filepath.Join(p.GitDir, "objects", "pack")} {
		if insideAny(writable, d) && !containsPath(writes, d) {
			args = append(args, "--bind-try", d, d)
		}
	}
	return args
}

func (p Policy) refDir(w string) string {
	if p.Worktree == "" {
		return w
	}
	for _, dir := range []string{filepath.Join(p.GitDir, "refs"), filepath.Join(p.GitDir, "logs")} {
		if inside(dir, w) {
			return filepath.Dir(w)
		}
	}
	return w
}

func (p Policy) gitFile() bool {
	info, err := os.Stat(p.GitDir)
	return err == nil && !info.IsDir()
}

func (p Policy) visible(path string) bool {
	return insideAny(p.Read, path) || insideAny(p.Write, path)
}

func (p Policy) deniedGitFiles() ([]string, error) {
	patterns := make([]*regexp.Regexp, 0, len(p.DenyWritePatterns))
	for _, s := range p.DenyWritePatterns {
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, fmt.Errorf("bwrap: deny pattern %q: %w", s, err)
		}
		patterns = append(patterns, re)
	}

	var found []string
	for _, root := range []string{filepath.Join(p.GitDir, "worktrees"), filepath.Join(p.GitDir, "modules")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			for _, re := range patterns {
				if re.MatchString(filepath.ToSlash(path)) {
					if d.Type()&fs.ModeSymlink != 0 {
						return &LinkError{Path: path}
					}
					found = append(found, path)
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("bwrap: list git files in %s: %w", root, err)
		}
	}
	return found, nil
}
