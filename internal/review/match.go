package review

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
)

type Matcher struct {
	pattern string
	segs    []string
}

func Compile(pattern string) (Matcher, error) {
	if pattern == "" {
		return Matcher{}, errors.New("empty pattern")
	}

	if strings.HasPrefix(pattern, "/") {
		return Matcher{}, fmt.Errorf("pattern %q: a leading / is not allowed", pattern)
	}

	p := pattern
	if strings.HasSuffix(p, "/") {
		p += "**"
	}

	var segs []string
	if !strings.Contains(p, "/") {
		segs = []string{"**", p}
	} else {
		segs = strings.Split(p, "/")
	}

	for _, s := range segs {
		if s == "" {
			return Matcher{}, fmt.Errorf("pattern %q: an empty segment", pattern)
		}

		if s == ".." {
			return Matcher{}, fmt.Errorf("pattern %q: .. is not allowed", pattern)
		}

		if _, err := path.Match(s, ""); err != nil {
			return Matcher{}, fmt.Errorf("pattern %q: %w", pattern, err)
		}
	}

	for i, s := range segs {
		segs[i] = strings.Map(foldRune, s)
	}

	return Matcher{pattern: pattern, segs: segs}, nil
}

func (m Matcher) String() string {
	return m.pattern
}

// a trailing ** needs at least one segment, so db/** matches the contents of db and not a file named db
func (m Matcher) Match(p string) bool {
	if p == "" || len(m.segs) == 0 {
		return false
	}

	names := strings.Split(fold(p), "/")

	ok := make([]bool, len(names)+1)
	ok[0] = true

	for i, seg := range m.segs {
		next := make([]bool, len(names)+1)

		switch {
		case seg == "**" && i == len(m.segs)-1:
			for j := range names {
				if ok[j] {
					for k := j + 1; k <= len(names); k++ {
						next[k] = true
					}

					break
				}
			}
		case seg == "**":
			for j := range ok {
				next[j] = ok[j] || (j > 0 && next[j-1])
			}
		default:
			for j, name := range names {
				if ok[j] {
					matched, _ := path.Match(seg, name)
					next[j+1] = matched
				}
			}
		}

		ok = next
	}

	return ok[len(names)]
}

// fold resolves a path the way case-insensitive and HFS+ file systems would, so a variant cannot dodge a pattern
func fold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if hfsIgnored(r) {
			continue
		}
		if full, ok := fullFolds[r]; ok {
			b.WriteString(full)
			continue
		}
		b.WriteRune(foldRune(r))
	}
	s = b.String()

	segs := strings.Split(s, "/")
	for i, seg := range segs {
		segs[i] = strings.TrimRight(seg, ". ")
	}

	return strings.Join(segs, "/")
}

var fullFolds = map[rune]string{
	'ß': "ss", 'ẞ': "ss", 'ﬀ': "ff", 'ﬁ': "fi", 'ﬂ': "fl", 'ﬃ': "ffi", 'ﬄ': "ffl", 'ﬅ': "st", 'ﬆ': "st",
}

// the smallest rune of the fold orbit maps ſ to s and the Kelvin sign to k, which ToLower leaves alone
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return unicode.ToLower(least)
}

func hfsIgnored(r rune) bool {
	return r >= 0x200c && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x206a && r <= 0x206f || r == 0xfeff
}
