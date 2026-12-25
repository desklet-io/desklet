package review

import (
	"regexp"
	"slices"
	"strings"
)

const (
	KindPrivateKey      = "private key"
	redactedMark        = "[redacted]"
	redactedPrivateKey  = "[redacted private key]"
	redactKeepPrefixLen = 4
	keyLineLen          = 64
)

type secretPattern struct {
	kind  string
	re    *regexp.Regexp
	group int
}

const keyName = `[A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`

var (
	keyBegin = regexp.MustCompile(`-{5}BEGIN ` + keyName)
	keyEnd   = regexp.MustCompile(`-{5}END ` + keyName)
	keyBlock = regexp.MustCompile(`(?s)-{5}BEGIN ` + keyName + `.*?(?:-{5}END ` + keyName + `|\z)`)
	keyBody  = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}\r?$`)
)

// PEM decoders drop spaces and tabs anywhere in the base64 body
var pemBlanks = strings.NewReplacer(" ", "", "\t", "")

var secretPatterns = []secretPattern{
	{kind: "AWS access key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: "GitHub token", re: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{60,}\b`)},
	{kind: "Slack token", re: regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)},
	{kind: "Anthropic key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)},
	{kind: "OpenAI key", re: regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{20,}\b`)},
	{kind: "Google API key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{kind: "Stripe key", re: regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{20,}\b`)},
	{
		kind:  "assigned secret",
		re:    regexp.MustCompile(`(?i)(?:api[_-]?key|secret|token|passw(?:or)?d)\b\s*[:=]\s*["']([^"'\s]{12,})["']`),
		group: 1,
	},
}

type Line struct {
	N    int
	Text string
}

type Finding struct {
	Line int
	Kind string
}

func SecretFile(path string) bool {
	i := slices.IndexFunc(families, func(f family) bool { return f.flag == KindSecretsRisk })
	return families[i].has(path)
}

func ScanAdded(lines []Line) []Finding {
	var found []Finding

	for _, l := range lines {
		if keyBegin.MatchString(l.Text) {
			found = append(found, Finding{Line: l.N, Kind: KindPrivateKey})
		}

		var taken []bool
		for _, p := range secretPatterns {
			hit := false
			for _, m := range p.re.FindAllStringIndex(l.Text, -1) {
				if taken == nil {
					taken = make([]bool, len(l.Text))
				}
				if slices.Contains(taken[m[0]:m[1]], true) {
					continue
				}

				for i := m[0]; i < m[1]; i++ {
					taken[i] = true
				}
				hit = true
			}

			if hit {
				found = append(found, Finding{Line: l.N, Kind: p.kind})
			}
		}
	}

	return found
}

func Redact(text string) string {
	text = keyBlock.ReplaceAllLiteralString(text, redactedPrivateKey)

	for _, p := range secretPatterns {
		text = redactPattern(text, p)
	}

	return text
}

func RedactPatchLines(lines []string) []string {
	out := make([]string, len(lines))
	var oldBlock, newBlock bool

	for i, line := range lines {
		if line == "" || !strings.ContainsRune(" +-", rune(line[0])) {
			out[i] = line
			continue
		}

		sign, body := line[0], line[1:]
		onOld, onNew := sign != '+', sign != '-'

		// every line of a key block stays as a line, so the hunk's line counts hold
		if (onOld && oldBlock) || (onNew && newBlock) {
			out[i] = string(sign) + redactedPrivateKey
			oldBlock, newBlock = stillOpen(oldBlock, onOld, body), stillOpen(newBlock, onNew, body)
			continue
		}

		if loc := keyBegin.FindStringIndex(body); loc != nil {
			oldBlock, newBlock = stillOpen(oldBlock, onOld, body[loc[1]:]), stillOpen(newBlock, onNew, body[loc[1]:])
		}

		out[i] = string(sign) + Redact(body)
	}

	redactKeyBodies(lines, out)

	return out
}

// a hunk can cut into a key block below its BEGIN line, so key-like base64 runs are redacted on their own
func redactKeyBodies(lines, out []string) {
	for _, side := range []byte{'-', '+'} {
		var run []int
		wide := false
		flush := func(redact bool) {
			if redact || wide {
				for _, j := range run {
					out[j] = lines[j][:1] + redactedPrivateKey
				}
			}
			run, wide = run[:0], false
		}

		for i, line := range lines {
			switch {
			case line == "" || !strings.ContainsRune(" +-", rune(line[0])):
				flush(false)
			case line[0] != ' ' && line[0] != side:
			case keyEnd.MatchString(line[1:]):
				flush(true)
			case keyBody.MatchString(pemBlanks.Replace(line[1:])):
				run = append(run, i)
				wide = wide || keyWide(line[1:])
			default:
				flush(false)
			}
		}
		flush(false)
	}
}

// a line with inner blanks counts only with a digit, + or /, so long prose stays
func keyWide(body string) bool {
	trimmed := strings.TrimSpace(body)
	joined := pemBlanks.Replace(trimmed)
	if len(joined) < keyLineLen {
		return false
	}

	return joined == trimmed || strings.ContainsAny(joined, "0123456789+/")
}

func stillOpen(block, touched bool, rest string) bool {
	if !touched {
		return block
	}
	return !keyEnd.MatchString(rest)
}

func redactPattern(text string, p secretPattern) string {
	matches := p.re.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return text
	}

	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[2*p.group], m[2*p.group+1]
		b.WriteString(text[last:start])
		b.WriteString(cut(text[start:end]))
		last = end
	}

	b.WriteString(text[last:])

	return b.String()
}

func cut(secret string) string {
	if r := []rune(secret); len(r) > redactKeepPrefixLen {
		secret = string(r[:redactKeepPrefixLen])
	}

	return secret + redactedMark
}
