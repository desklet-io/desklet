package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var toolNames = []string{
	"AGENTS.md", "AGENTS.override.md", "AGENT.md", "CLAUDE.md", "CLAUDE.local.md", "GEMINI.md",
	"conftest.py", "sitecustomize.py", "usercustomize.py",
	"Makefile", "GNUmakefile", "justfile", "go.work",
	"Directory.Build.props", "Directory.Build.targets", "Directory.Packages.props",
	"desktop.ini", "autorun.inf",
}

const (
	maxNameBytes = 200
	maxUniqueTry = 10000
	maxPartTry   = 10
)

func safeName(title, fallback string) string {
	if name := sanitizeName(title); name != "" {
		return name
	}
	if name := sanitizeName(fallback); name != "" {
		return name
	}
	return "item"
}

func sanitizeName(s string) string {
	name := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:<>"|?*`, r) || unicode.IsControl(r) || isBidi(r) || invisible(r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(s, "_"))
	return protectName(fitName(strings.Trim(name, ". ")))
}

func protectName(name string) string {
	toolName := slices.ContainsFunc(toolNames, func(n string) bool { return strings.EqualFold(n, name) })
	if reservedWindowsName(name) || strings.HasPrefix(name, "-") || toolName {
		return fitName("_" + name)
	}
	return name
}

func fitName(name string) string {
	if len(name) <= maxNameBytes {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) >= maxNameBytes/2 {
		ext = ""
	}
	return strings.TrimRight(truncateUTF8(strings.TrimSuffix(name, ext), maxNameBytes-len(ext))+ext, ". ")
}

func reservedWindowsName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	switch strings.ToUpper(strings.TrimRight(stem, " ")) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

func isBidi(r rune) bool {
	return r == 0x061c || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type existsError struct{ path string }

func (e *existsError) Error() string { return e.path + " already exists" }

func refuseExisting(dest string) error {
	if _, err := os.Lstat(dest); err == nil {
		return &existsError{dest}
	}
	return nil
}

func saveTo(dest string, force bool, r io.Reader) (err error) {
	if !force {
		if err := refuseExisting(dest); err != nil {
			return err
		}
	}
	f, err := createPart(filepath.Dir(dest), filepath.Base(dest))
	if err != nil {
		return fmt.Errorf("create %s: %w", dest, err)
	}
	part := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(part)
		}
	}()
	if _, err := io.Copy(f, r); err != nil {
		return fmt.Errorf("write %s: %w", dest, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", part, err)
	}
	if force {
		if err := os.Rename(part, dest); err != nil {
			return fmt.Errorf("rename %s: %w", part, err)
		}
		return nil
	}
	return linkNew(part, dest)
}

func createPart(dir, base string) (*os.File, error) {
	var err error
	for range maxPartTry {
		suffix := make([]byte, 4)
		_, _ = rand.Read(suffix)
		name := "." + base + "." + hex.EncodeToString(suffix) + ".part"
		var f *os.File
		f, err = os.OpenFile(filepath.Join(dir, name), //nolint:gosec // the umask decides the mode
			os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return nil, err
}

func linkNew(part, dest string) error {
	err := os.Link(part, dest)
	if errors.Is(err, fs.ErrExist) {
		return &existsError{dest}
	}
	if err != nil {
		// filesystems without hard links (FAT, some network mounts)
		if err := os.Rename(part, dest); err != nil {
			return fmt.Errorf("rename %s: %w", part, err)
		}
		return nil
	}
	_ = os.Remove(part)
	return nil
}

func destFor(output, name string) (string, error) {
	if output == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working dir: %w", err)
		}
		return filepath.Join(wd, name), nil
	}
	if strings.HasSuffix(output, "/") || strings.HasSuffix(output, string(filepath.Separator)) {
		return filepath.Join(output, name), nil
	}
	if fi, err := os.Stat(output); err == nil && fi.IsDir() {
		return filepath.Join(output, name), nil
	}
	return output, nil
}

func uniqueIn(dir, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i <= maxUniqueTry; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		p := filepath.Join(dir, candidate)
		_, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
		if err != nil {
			return "", fmt.Errorf("check %s: %w", p, err)
		}
	}
	return "", fmt.Errorf("no free name for %s in %s", name, dir)
}
