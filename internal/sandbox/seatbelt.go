package sandbox

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const seatbeltBase = `(version 1)
(deny default)
(allow process-fork process-exec)
(allow process-info* (target same-sandbox))
(allow signal (target same-sandbox))
(allow sysctl-read file-read-metadata)
(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo"))
`

const seatbeltDevices = `(literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom")`

type sbpl struct {
	text   strings.Builder
	params []string
}

func SeatbeltProfile(p Policy) (text string, params []string) {
	var writes, inTrees []string
	for _, w := range p.Write {
		if insideAny(p.DenyWriteTrees, w) {
			inTrees = append(inTrees, w)
		} else {
			writes = append(writes, w)
		}
	}

	s := &sbpl{}
	s.text.WriteString(seatbeltBase)
	s.rule("allow file-read*", `(literal "/") `+seatbeltDevices, s.filters("R", "subpath", p.Read))
	s.rule("deny file-read*", "", s.filters("HR", "subpath", p.HideRead))
	s.rule("allow file-read*", "", s.filters("RA", "subpath", p.ReadAgain))
	s.rule("deny file-read*", "", s.filters("DR", "literal", p.DenyRead))
	s.rule("allow file-write*", `(literal "/dev/null")`, s.filters("W", "subpath", writes))
	s.text.WriteString("(allow file-ioctl (literal \"/dev/null\"))\n")
	s.rule("deny file-write*", "", s.filters("DT", "subpath", p.DenyWriteTrees))
	s.rule("allow file-write*", "", s.filters("WT", "subpath", inTrees))
	if len(inTrees) > 0 {
		s.rule("deny file-write*", "", s.filters("DH", "subpath", p.closedTrees(inTrees)))
	}
	s.rule("deny file-write*", "", s.filters("DW", "literal", p.DenyWrite)+" "+s.filters("DP", "regex", p.DenyWritePatterns))
	// git adds objects under new names, so only existing ones lose their write, chmod and unlink rights
	s.rule("deny file-write-data file-write-mode file-write-unlink", "", s.filters("IP", "regex", p.ImmutablePatterns))
	if p.GitDir != "" {
		// git never makes links here, and a linked admin folder makes git delete outside the repository
		s.rule("deny file-write-create", "", "(require-all "+s.filters("GL", "subpath", []string{p.GitDir})+" (vnode-type SYMLINK))")
	}
	// Seatbelt checks a rename only against its two paths, so moving a parent away would bypass the denies under it
	s.rule("deny file-write-unlink", "", s.filters("DA", "literal", p.denyAncestors())+" "+
		s.filters("DAP", "regex", p.denyParentPatterns()))

	var ports []string
	for _, e := range []struct {
		key  string
		port int
	}{{"PROXY_PORT", p.Proxy.Port}, {"GATEWAY_PORT", p.Gateway.Port}} {
		if e.port > 0 {
			s.params = append(s.params, e.key+"="+strconv.Itoa(e.port))
			ports = append(ports, fmt.Sprintf(`(remote ip (string-append "localhost:" (param %q)))`, e.key))
		}
	}
	s.rule("allow network-outbound", "", strings.Join(ports, " "))

	return s.text.String(), s.params
}

func (s *sbpl) filters(prefix, kind string, values []string) string {
	parts := make([]string, 0, len(values))
	for i, v := range values {
		key := prefix + strconv.Itoa(i)
		s.params = append(s.params, key+"="+v)
		parts = append(parts, fmt.Sprintf(`(%s (param %q))`, kind, key))
	}
	return strings.Join(parts, " ")
}

func (s *sbpl) rule(action, fixed, filters string) {
	all := strings.TrimSpace(fixed + " " + filters)
	// a rule with no filter matches every path
	if all == "" {
		return
	}
	fmt.Fprintf(&s.text, "(%s %s)\n", action, all)
}

func (p Policy) denyAncestors() []string {
	var dirs []string
	for _, path := range append(slices.Clone(p.DenyWrite), p.DenyWriteTrees...) {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			dirs = appendUnique(dirs, dir)
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return appendUnique(dirs, p.GitMetaDirs...)
}

func (p Policy) denyParentPatterns() []string {
	if p.GitDir == "" {
		return nil
	}
	git := regexp.QuoteMeta(filepath.ToSlash(p.GitDir))
	return []string{
		"^" + git + `/worktrees(/[^/]+)?$`,
		"^" + git + `/modules(/[^/]+(/modules/[^/]+)*)?$`,
	}
}

func (p Policy) closedTrees(inTrees []string) []string {
	var out []string
	for _, t := range p.DenyWriteTrees {
		if !slices.ContainsFunc(inTrees, func(w string) bool { return inside(t, w) }) {
			out = append(out, t)
		}
	}
	return out
}
