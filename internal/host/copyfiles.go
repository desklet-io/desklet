package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/review"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const (
	copyRulesPath  = ".desklet/copy.toml"
	maxCopyRules   = 64 << 10
	maxCopyEntries = 20
	maxCopyBytes   = int64(50 << 20)

	textCopyRules    = "Could not read .desklet/copy.toml: %s"
	textCopyLeft     = "Left %s out of the copy: %s"
	textCopyLeftover = "Left the files of .desklet/copy.toml out of the copy: " +
		"a program from an earlier run may still be running in it until you restart your Mac."

	reasonNotLocal    = "it is not a path inside the folder"
	reasonReserved    = "Desklet keeps it out of every copy"
	reasonCredentials = "it holds keys or credentials" //nolint:gosec // a reason shown to the person, not a secret
	reasonRunsCode    = "it runs code or holds agent settings"
	reasonNotIgnored  = "git does not ignore it"
	reasonMissing     = "the folder has nothing there"
	reasonThroughLink = "its path goes through a link"
	reasonNotDir      = "it is not a folder"
	reasonNotFile     = "it is not a file"
	reasonFailed      = "it could not be placed"
)

var (
	reasonTooMany  = fmt.Sprintf("the file lists more than %d entries", maxCopyEntries)
	reasonTooLarge = fmt.Sprintf("the copied files would be larger than %d MiB", maxCopyBytes>>20)
)

type copyRules struct {
	Link []string `toml:"link"`
	Copy []string `toml:"copy"`
}

type copyRefusal struct {
	path, reason string
}

func parseCopyRules(data []byte) (copyRules, error) {
	if len(data) > maxCopyRules {
		return copyRules{}, fmt.Errorf("the file is larger than %d KiB", maxCopyRules>>10)
	}

	var rules copyRules
	md, err := toml.Decode(string(data), &rules)
	if err != nil {
		return copyRules{}, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return copyRules{}, fmt.Errorf("unknown key %q", undecoded[0].String())
	}
	return rules, nil
}

func (r *runner) prepareCopy(ctx context.Context, cp, tree, store string) []string {
	w, ok, err := r.opts.Dir.LoadWorktree(r.start.Task.ID)
	switch {
	case err != nil:
		return []string{fmt.Sprintf(textCopyRules, clip(err.Error(), maxUnavailable))}
	case ok && proc.SameBoot(w.LeftoverBoot):
		return []string{textCopyLeftover}
	}

	data, err := r.readCopyRules(ctx, cp, tree, store)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var rules copyRules
	if err == nil {
		rules, err = parseCopyRules(data)
	}
	if err != nil {
		return []string{fmt.Sprintf(textCopyRules, clip(err.Error(), maxUnavailable))}
	}

	links, refused := placeCopyFiles(ctx, cp, rules)
	r.linked = links

	var notes []string
	for _, f := range refused {
		notes = append(notes, fmt.Sprintf(textCopyLeft, f.path, f.reason))
	}
	return notes
}

// a resolution's base tree holds the source's side of the merge, so its rules come from the target, as its attributes
func (r *runner) readCopyRules(ctx context.Context, cp, tree, store string) ([]byte, error) {
	if r.merge != nil {
		return changes.ReadCommit(ctx, cp, store, r.merge.Target, copyRulesPath)
	}
	return changes.ReadTree(ctx, cp, store, tree, copyRulesPath)
}

func placeCopyFiles(ctx context.Context, cp string, rules copyRules) (links []string, refused []copyRefusal) {
	source, ok := changes.CopySource(cp)
	if !ok {
		return nil, nil
	}

	type entry struct {
		path string
		link bool
	}
	var entries []entry
	for i, p := range slices.Concat(rules.Link, rules.Copy) {
		reason := copyPathReason(p)
		if i >= maxCopyEntries {
			reason = reasonTooMany
		}
		if reason != "" {
			refused = append(refused, copyRefusal{p, reason})
			continue
		}
		entries = append(entries, entry{path: path.Clean(p), link: i < len(rules.Link)})
	}

	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.path
	}
	ignored, err := changes.Ignored(ctx, source, paths)
	if err != nil {
		for _, e := range entries {
			refused = append(refused, copyRefusal{e.path, reasonFailed})
		}
		return nil, refused
	}

	budget := maxCopyBytes
	for _, e := range entries {
		var reason string
		switch {
		case !ignored[e.path]:
			reason = reasonNotIgnored
		case e.link:
			if reason = placeLink(cp, source, e.path); reason == "" && changes.IsDependencyLink(cp, e.path) {
				links = append(links, e.path)
			}
		default:
			reason = placeCopy(cp, source, e.path, &budget)
		}
		if reason != "" {
			refused = append(refused, copyRefusal{e.path, reason})
		}
	}
	return links, refused
}

func copyPathReason(p string) string {
	local := filepath.FromSlash(p)
	if strings.Contains(p, `\`) || !filepath.IsLocal(local) || path.Clean(p) == "." {
		return reasonNotLocal
	}

	p = path.Clean(p)
	if changes.Forbidden([]changes.Change{{Path: p}}) != "" {
		return reasonReserved
	}
	if sandbox.CredentialName(path.Base(p)) {
		return reasonCredentials
	}

	flags := review.Classify(p, review.Default()).Flags
	switch {
	case slices.Contains(flags, review.KindRunsCode) || slices.Contains(flags, review.KindAgentRules):
		return reasonRunsCode
	case slices.Contains(flags, review.KindSecretsRisk) && !envFile(p):
		return reasonCredentials
	}
	return ""
}

// env files are what a project needs to run its tests, and a run in place reads them anyway
func envFile(p string) bool {
	name := path.Base(p)
	return name == ".env" || strings.HasPrefix(name, ".env.")
}

func placeLink(cp, source, p string) string {
	info, reason := sourceEntry(source, p)
	switch {
	case reason != "":
		return reason
	case !info.IsDir():
		return reasonNotDir
	}

	dst, reason := copyDest(cp, p)
	if reason != "" || dst == "" {
		return reason
	}
	target, _ := changes.DependencyTarget(cp, p)
	if err := os.Symlink(target, dst); err != nil {
		return reasonFailed
	}
	return ""
}

func placeCopy(cp, source, p string, budget *int64) string {
	info, reason := sourceEntry(source, p)
	switch {
	case reason != "":
		return reason
	case !info.Mode().IsRegular():
		return reasonNotFile
	}

	dst, reason := copyDest(cp, p)
	if reason != "" || dst == "" {
		return reason
	}
	if info.Size() > *budget {
		return reasonTooLarge
	}
	n, err := copyFile(filepath.Join(source, filepath.FromSlash(p)), dst, info.Mode().Perm(), *budget)
	*budget -= n
	if err != nil {
		_ = os.Remove(dst)
		return reasonFailed
	}
	return ""
}

func sourceEntry(source, p string) (info fs.FileInfo, reason string) {
	root, err := filepath.EvalSymlinks(source)
	if err != nil {
		return nil, reasonFailed
	}

	src := filepath.Join(root, filepath.FromSlash(p))
	resolved, err := filepath.EvalSymlinks(src)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, reasonMissing
	case err != nil:
		return nil, reasonFailed
	case resolved != src:
		return nil, reasonThroughLink
	}

	if info, err = os.Lstat(src); err != nil {
		return nil, reasonFailed
	}
	return info, ""
}

// an empty path means the entry is already there; a link the agent left in a reused copy is never followed
func copyDest(cp, p string) (dst, reason string) {
	dir := cp
	parts := strings.Split(p, "/")
	for _, name := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, name)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(dir, 0o750); err != nil {
				return "", reasonFailed
			}
			continue
		}
		if err != nil {
			return "", reasonFailed
		}
		if !info.IsDir() {
			return "", reasonThroughLink
		}
	}

	dst = filepath.Join(cp, filepath.FromSlash(p))
	if _, err := os.Lstat(dst); err == nil {
		return "", ""
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", reasonFailed
	}
	return dst, ""
}

func copyFile(src, dst string, perm fs.FileMode, limit int64) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = errors.New("the file grew past the limit")
	}
	return n, err
}
