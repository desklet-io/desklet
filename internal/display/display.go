package display

import (
	"path/filepath"
	"strings"
	"unicode"

	"github.com/desklet-io/desklet/internal/folders"
)

var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

func Normalize(s string) string {
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, lineBreaks.Replace(s))
	return strings.TrimRight(s, "\n")
}

func OneLine(s string) string {
	return strings.ReplaceAll(Normalize(s), "\n", " ")
}

func ReportPath(home, path string) string {
	if short, ok := HomePath(home, path); ok {
		return short
	}
	return path
}

func HomePath(home, path string) (string, bool) {
	if home == "" {
		return "", false
	}
	for _, h := range []string{home, folders.ResolveLoose(home)} {
		if rel, ok := Under(h, path); ok {
			return strings.TrimSuffix("~/"+rel, "/."), true
		}
	}
	return "", false
}

func Under(root, p string) (string, bool) {
	if root == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
