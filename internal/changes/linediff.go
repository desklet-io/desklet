package changes

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

const (
	maxEdits     = 2000
	hunkContext  = 3
	noNewlineEOF = "\\ No newline at end of file\n"
)

type op struct {
	kind byte
	line string
}

type lineDiff struct {
	added, removed int
	ops            []op
}

func diffLines(a, b []byte) lineDiff {
	x, y := splitLines(a), splitLines(b)

	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}

	mid, ok := editScript(x[pre:len(x)-suf], y[pre:len(y)-suf])
	if !ok {
		return replaced(x, y)
	}

	var d lineDiff
	d.ops = make([]op, 0, pre+len(mid)+suf)
	for _, l := range x[:pre] {
		d.ops = append(d.ops, op{' ', l})
	}
	d.ops = append(d.ops, mid...)
	for _, l := range x[len(x)-suf:] {
		d.ops = append(d.ops, op{' ', l})
	}

	for _, o := range mid {
		switch o.kind {
		case '+':
			d.added++
		case '-':
			d.removed++
		}
	}
	return d
}

func replaced(x, y []string) lineDiff {
	d := lineDiff{added: len(y), removed: len(x), ops: make([]op, 0, len(x)+len(y))}
	for _, l := range x {
		d.ops = append(d.ops, op{'-', l})
	}
	for _, l := range y {
		d.ops = append(d.ops, op{'+', l})
	}
	return d
}

func editScript(a, b []string) ([]op, bool) {
	n, m := len(a), len(b)
	if n+m == 0 {
		return nil, true
	}

	limit := min(n+m, maxEdits)
	off := limit + 1
	v := make([]int, 2*limit+3)
	trace := make([][]int, 0, 16)

	for d := 0; d <= limit; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}

			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[off+k] = x

			if x >= n && y >= m {
				trace = append(trace, slices.Clone(v[off-d:off+d+1]))
				return backtrack(a, b, trace), true
			}
		}
		trace = append(trace, slices.Clone(v[off-d:off+d+1]))
	}
	return nil, false
}

func backtrack(a, b []string, trace [][]int) []op {
	x, y := len(a), len(b)
	var ops []op

	for d := len(trace) - 1; d > 0; d-- {
		prev := trace[d-1]
		at := func(k int) int { return prev[k+d-1] }

		k := x - y
		prevK := k - 1
		if k == -d || (k != d && at(k-1) < at(k+1)) {
			prevK = k + 1
		}
		prevX := at(prevK)
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			ops = append(ops, op{' ', a[x-1]})
			x--
			y--
		}

		if prevK == k+1 {
			ops = append(ops, op{'+', b[y-1]})
			y--
		} else {
			ops = append(ops, op{'-', a[x-1]})
			x--
		}
	}

	for x > 0 && y > 0 {
		ops = append(ops, op{' ', a[x-1]})
		x--
		y--
	}

	slices.Reverse(ops)
	return ops
}

func splitLines(data []byte) []string {
	var lines []string
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			lines = append(lines, string(data))
			break
		}
		lines = append(lines, string(data[:i+1]))
		data = data[i+1:]
	}
	return lines
}

func (d lineDiff) hunks() []byte {
	var out bytes.Buffer
	ops := d.ops

	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}

		from := max(i-hunkContext, 0)
		to := i
		for j := i; j < len(ops); j++ {
			if ops[j].kind == ' ' {
				continue
			}
			if j-to > 2*hunkContext {
				break
			}
			to = j + 1
		}
		to = min(to+hunkContext, len(ops))

		writeHunk(&out, ops, from, to)
		i = to
	}
	return out.Bytes()
}

func writeHunk(out *bytes.Buffer, ops []op, from, to int) {
	oldStart, newStart := 1, 1
	for _, o := range ops[:from] {
		if o.kind != '+' {
			oldStart++
		}
		if o.kind != '-' {
			newStart++
		}
	}

	var oldLen, newLen int
	for _, o := range ops[from:to] {
		if o.kind != '+' {
			oldLen++
		}
		if o.kind != '-' {
			newLen++
		}
	}

	fmt.Fprintf(out, "@@ -%s +%s @@\n", hunkRange(oldStart, oldLen), hunkRange(newStart, newLen))
	for _, o := range ops[from:to] {
		out.WriteByte(o.kind)
		out.WriteString(showNUL(o.line))
		if !strings.HasSuffix(o.line, "\n") {
			out.WriteString("\n" + noNewlineEOF)
		}
	}
}

func showNUL(line string) string {
	return strings.ReplaceAll(line, "\x00", "\u2400")
}

func hunkRange(start, n int) string {
	switch n {
	case 0:
		return fmt.Sprintf("%d,0", start-1)
	case 1:
		return fmt.Sprintf("%d", start)
	default:
		return fmt.Sprintf("%d,%d", start, n)
	}
}
