package changes

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

const (
	maxPatch  = 8 << 20
	scanBatch = 4096
)

type Line struct {
	N    int
	Text string
}

type Finding struct {
	Path string
	Line int
	Kind string
}

type PatchOpts struct {
	Max      int
	Secret   func(path string) bool
	Lockfile func(path string) bool
	Scan     func(added []Line) []Finding
	Redact   func(lines []string) []string
}

type Patch struct {
	Bytes    []byte
	Findings []Finding
}

type modePair struct {
	old, new string
}

type section struct {
	path, old string
	header    []string
	files     []string
	hunks     []string
	size      int
	bare      bool
	inHunks   bool
	tampered  bool
	next      int
	added     []Line
}

type patcher struct {
	opts     PatchOpts
	sections []*section
	findings []Finding
	total    int
}

func (s *Set) Patch(ctx context.Context, opts PatchOpts) (Patch, error) {
	if opts.Max <= 0 {
		opts.Max = maxPatch
	}
	p := &patcher{opts: opts}

	if s.base != nil && len(s.order) > 0 {
		if err := p.git(ctx, s); err != nil {
			return Patch{}, err
		}
	}

	extra := slices.Clone(s.extra)
	slices.SortFunc(extra, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	for _, f := range extra {
		p.written(s, f)
	}

	p.fit()
	return Patch{Bytes: p.bytes(), Findings: p.findings}, nil
}

func (p *patcher) git(ctx context.Context, s *Set) error {
	spec := []string{"."}
	for _, t := range s.Tampered {
		if t.Path == "" {
			p.headersOnly(s, s.order)
			return nil
		}
		spec = append(spec, ":(exclude,literal)"+t.Path)
	}

	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	args := slices.Concat([]string{"diff-tree", "-r", "-p", "-M", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/", "--submodule=short", s.from, s.Tree, "--"}, spec)
	cmd := s.base.git().verified(s.store).command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("diff-tree: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("diff-tree: %w", err)
	}

	readErr := p.read(bufio.NewReaderSize(out, 64<<10), s)
	if readErr != nil {
		_, _ = io.Copy(io.Discard, out)
	}
	if err := cmd.Wait(); err != nil {
		return gitError("diff-tree", err, stderr.String())
	}
	return readErr
}

func (p *patcher) read(r *bufio.Reader, s *Set) error {
	var sec *section
	var f File
	n := 0

	for {
		line, err := readLine(r, p.opts.Max+1)
		if line != "" || err == nil {
			if strings.HasPrefix(line, "diff --git ") {
				if sec != nil {
					p.finish(s, sec, f)
				}
				k := slices.IndexFunc(s.order[n:], func(f File) bool { return gitHeader(f) == line })
				if k < 0 {
					return fmt.Errorf("patch: section %q matches no changed file", line)
				}
				p.headersOnly(s, s.order[n:n+k])
				f = s.order[n+k]
				n += k + 1
				sec = p.start(s, f, line)
			} else if sec != nil {
				p.line(sec, line)
			}
		}

		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read patch: %w", err)
		}
	}

	if sec != nil {
		p.finish(s, sec, f)
	}
	p.headersOnly(s, s.order[n:])
	return nil
}

// diff-tree writes no section for two blobs that read the same, which only a lying object can cause
func (p *patcher) headersOnly(s *Set, files []File) {
	for _, f := range files {
		p.close(p.start(s, f, gitHeader(f)))
	}
}

func (p *patcher) start(s *Set, f File, header string) *section {
	sec := &section{path: f.Path, old: f.OldPath, tampered: s.TamperedFile(f)}
	sec.header = []string{header}
	sec.size = len(header) + 1
	return sec
}

func (p *patcher) line(sec *section, line string) {
	switch {
	case sec.inHunks || strings.HasPrefix(line, "@@ "):
		p.hunk(sec, line)
	case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "Binary files "):
		sec.files = append(sec.files, line)
		sec.size += len(line) + 1
	default:
		sec.header = append(sec.header, line)
		sec.size += len(line) + 1
	}
}

func (p *patcher) hunk(sec *section, line string) {
	sec.inHunks = true
	line = showNUL(line)
	if sec.tampered {
		return
	}

	switch {
	case strings.HasPrefix(line, "@@ "):
		sec.next = hunkStart(line)
	case strings.HasPrefix(line, "+"):
		sec.added = append(sec.added, Line{N: sec.next, Text: line[1:]})
		sec.next++
		if len(sec.added) >= scanBatch {
			p.scan(sec)
		}
	case line == "" || strings.HasPrefix(line, " "):
		sec.next++
	}

	if sec.bare {
		return
	}
	sec.hunks = append(sec.hunks, line)
	sec.size += len(line) + 1
	if p.total+sec.size > p.opts.Max {
		p.makeRoom(sec)
	}
}

func (p *patcher) makeRoom(sec *section) {
	if !p.lockfile(sec) {
		for _, done := range p.sections {
			if p.total+sec.size <= p.opts.Max {
				return
			}
			if done.bare || !p.lockfile(done) {
				continue
			}
			p.total -= done.size
			done.strip()
			p.total += done.size
		}
	}
	if p.total+sec.size > p.opts.Max {
		sec.strip()
	}
}

func (p *patcher) finish(s *Set, sec *section, f File) {
	if d, ok := s.diffs[f.Path]; ok && !sec.tampered && len(sec.files) == 1 &&
		strings.HasPrefix(sec.files[0], "Binary files ") {
		sec.size -= len(sec.files[0]) + 1
		sec.files = nil
		p.lineDiff(sec, f, d)
	}
	p.close(sec)
}

func (p *patcher) written(s *Set, f File) {
	sec := &section{path: f.Path, old: f.OldPath, tampered: s.TamperedFile(f)}
	modes := s.modes[f.Path]

	sec.header = append(sec.header, gitHeader(f))
	switch f.Status {
	case StatusAdded:
		sec.header = append(sec.header, "new file mode "+modes.new)
	case StatusDeleted:
		sec.header = append(sec.header, "deleted file mode "+modes.old)
	default:
		if modes.old != modes.new && modes.old != "" && modes.new != "" {
			sec.header = append(sec.header, "old mode "+modes.old, "new mode "+modes.new)
		}
		if f.OldPath != "" {
			sec.header = append(sec.header, "rename from "+quoteName(f.OldPath), "rename to "+quoteName(f.Path))
		}
	}
	for _, l := range sec.header {
		sec.size += len(l) + 1
	}

	d, ok := s.diffs[f.Path]
	switch {
	case sec.tampered:
	case ok:
		p.lineDiff(sec, f, d)
	case f.Binary:
		from, to := fileNames(f)
		line := fmt.Sprintf("Binary files %s and %s differ", from, to)
		sec.files = append(sec.files, line)
		sec.size += len(line) + 1
	}
	p.close(sec)
}

func (p *patcher) lineDiff(sec *section, f File, d lineDiff) {
	if len(d.ops) == 0 || (d.added == 0 && d.removed == 0) {
		return
	}

	from, to := fileNames(f)
	for _, l := range []string{"--- " + tabbed(from), "+++ " + tabbed(to)} {
		sec.files = append(sec.files, l)
		sec.size += len(l) + 1
	}
	for _, l := range strings.Split(strings.TrimSuffix(string(d.hunks()), "\n"), "\n") {
		p.hunk(sec, l)
	}
}

func (p *patcher) close(sec *section) {
	p.scan(sec)

	secret := p.opts.Secret != nil && (p.opts.Secret(sec.path) || (sec.old != "" && p.opts.Secret(sec.old)))
	if secret || sec.tampered {
		sec.strip()
	}
	if !sec.bare && p.opts.Redact != nil {
		redacted := p.opts.Redact(sec.hunks)
		for i := range redacted {
			sec.size += len(redacted[i]) - len(sec.hunks[i])
		}
		sec.hunks = redacted
	}
	p.sections = append(p.sections, sec)
	p.total += sec.size
}

func (p *patcher) scan(sec *section) {
	if len(sec.added) == 0 {
		return
	}
	if p.opts.Scan != nil {
		for _, found := range p.opts.Scan(sec.added) {
			found.Path = strings.ToValidUTF8(sec.path, "�")
			p.findings = append(p.findings, found)
		}
	}
	sec.added = sec.added[:0]
}

func (sec *section) strip() {
	sec.bare = true
	sec.files, sec.hunks = nil, nil
	sec.size = 0
	for _, l := range sec.header {
		sec.size += len(l) + 1
	}
}

func (p *patcher) fit() {
	total := 0
	for _, sec := range p.sections {
		total += sec.size
	}
	if total <= p.opts.Max {
		return
	}

	order := slices.Clone(p.sections)
	slices.SortStableFunc(order, func(a, b *section) int {
		if la, lb := p.lockfile(a), p.lockfile(b); la != lb {
			if la {
				return -1
			}
			return 1
		}
		return b.size - a.size
	})
	for _, sec := range order {
		if total <= p.opts.Max {
			return
		}
		if sec.bare {
			continue
		}
		total -= sec.size
		sec.strip()
		total += sec.size
	}

	for total > p.opts.Max && len(p.sections) > 0 {
		total -= p.sections[len(p.sections)-1].size
		p.sections = p.sections[:len(p.sections)-1]
	}
}

func (p *patcher) lockfile(sec *section) bool {
	return p.opts.Lockfile != nil && p.opts.Lockfile(sec.path)
}

func (p *patcher) bytes() []byte {
	var out bytes.Buffer
	for _, sec := range p.sections {
		for _, part := range [][]string{sec.header, sec.files, sec.hunks} {
			for _, l := range part {
				out.WriteString(l)
				out.WriteByte('\n')
			}
		}
	}
	return out.Bytes()
}

func (s *Set) TamperedFile(f File) bool {
	for _, t := range s.Tampered {
		if t.Path == "" {
			return true
		}
		for _, p := range []string{f.Path, f.OldPath} {
			if p != "" && (p == t.Path || strings.HasPrefix(p, t.Path+"/")) {
				return true
			}
		}
	}
	return false
}

func readLine(r *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf) < limit {
			buf = append(buf, chunk[:min(len(chunk), limit-len(buf))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return strings.TrimSuffix(string(buf), "\n"), err
	}
}

func hunkStart(header string) int {
	i := strings.Index(header, " +")
	if i < 0 {
		return 1
	}
	rest := header[i+2:]
	if j := strings.IndexAny(rest, ", "); j >= 0 {
		rest = rest[:j]
	}
	n, err := strconv.Atoi(rest)
	if err != nil {
		return 1
	}
	return max(n, 1)
}

func gitHeader(f File) string {
	old := f.OldPath
	if old == "" {
		old = f.Path
	}
	return "diff --git " + quoteName("a/"+old) + " " + quoteName("b/"+f.Path)
}

func fileNames(f File) (from, to string) {
	old := f.OldPath
	if old == "" {
		old = f.Path
	}
	from, to = quoteName("a/"+old), quoteName("b/"+f.Path)
	switch f.Status {
	case StatusAdded:
		from = "/dev/null"
	case StatusDeleted:
		to = "/dev/null"
	}
	return from, to
}

func tabbed(name string) string {
	if name != "/dev/null" && strings.Contains(name, " ") {
		return name + "\t"
	}
	return name
}

func quoteName(name string) string {
	if !strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == '"' || r == '\\' || r == 0x7f }) {
		return name
	}

	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(name); i++ {
		switch c := name[i]; c {
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\v':
			b.WriteString(`\v`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\%03o`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
