package changes

import (
	"slices"
	"strings"
)

var reservedNames = []string{".git", ".desklet", ".gitmodules", ".lfsconfig"}

func Forbidden(list []Change) string {
	for _, c := range list {
		if c.OldMode == modeGitlink || c.NewMode == modeGitlink {
			return c.Path
		}
		if slices.ContainsFunc(strings.Split(c.Path, "/"), reserved) {
			return c.Path
		}
	}
	return ""
}

// reserved matches the way case-insensitive and HFS+ or NTFS file systems would resolve the name
func reserved(name string) bool {
	n := strings.Map(func(r rune) rune {
		if hfsIgnored(r) {
			return -1
		}
		return r
	}, name)
	n = strings.TrimRight(n, ". ")

	for _, r := range reservedNames {
		if strings.EqualFold(n, r) {
			return true
		}
	}
	up := strings.ToUpper(n)
	return strings.HasPrefix(up, "GIT~") || strings.HasPrefix(up, "GITMOD~") || strings.HasPrefix(up, "DESKLE~")
}

func hfsIgnored(r rune) bool {
	return r >= 0x200c && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x206a && r <= 0x206f || r == 0xfeff
}
