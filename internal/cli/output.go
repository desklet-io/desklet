package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf8"

	"github.com/jessevdk/go-flags"
	"golang.org/x/term"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/credentials"
)

const (
	loginHint     = "run `desklet login`"
	schemaVersion = 1
)

type printer struct {
	out, err io.Writer
	json     bool
}

func (p printer) printJSON(v any) error {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode json: %w", err)
	}

	data := raw.Bytes()
	if rest, ok := bytes.CutPrefix(data, []byte("{")); ok {
		versioned := fmt.Appendf(nil, `{"schemaVersion":%d`, schemaVersion)
		if !bytes.HasPrefix(rest, []byte("}")) {
			versioned = append(versioned, ',')
		}
		versioned = append(versioned, rest...)
		data = versioned
	}

	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return fmt.Errorf("encode json: %w", err)
	}

	if _, err := p.out.Write(escapeC1(buf.Bytes())); err != nil {
		return fmt.Errorf("write json: %w", err)
	}
	return nil
}

// encoding/json leaves U+0080..U+009F raw, and a terminal reads U+009B as CSI
func escapeC1(b []byte) []byte {
	if !bytes.ContainsFunc(b, func(r rune) bool { return r >= 0x80 && r <= 0x9f }) {
		return b
	}
	out := make([]byte, 0, len(b)+16)
	for i := 0; i < len(b); i++ {
		if b[i] == 0xc2 && i+1 < len(b) && b[i+1] >= 0x80 && b[i+1] <= 0x9f {
			out = fmt.Appendf(out, `\u%04x`, b[i+1])
			i++
			continue
		}
		out = append(out, b[i])
	}
	return out
}

func (p printer) table(headers []string, rows [][]string) error {
	tw := tabwriter.NewWriter(p.out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, strings.Join(headers, "\t"))
	cell := strings.NewReplacer("\t", " ", "\n", " ")
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = cell.Replace(clean(v))
		}
		_, _ = fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("write table: %w", err)
	}
	return nil
}

func (p printer) info(format string, args ...any) {
	_, _ = fmt.Fprintln(p.err, clean(fmt.Sprintf(format, args...)))
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r >= 0x7f && r <= 0x9f || isBidi(r) || invisible(r) {
			return -1
		}
		return r
	}, s)
}

func section(p printer, title, empty string, rows [][]string, headers ...string) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintf(p.out, "\n%s: %s\n", title, empty)
		return err
	}
	if _, err := fmt.Fprintf(p.out, "\n%s:\n", title); err != nil {
		return err
	}
	return p.table(headers, rows)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func works(inPlace bool) string {
	if inPlace {
		return "in place"
	}
	return "separate copy"
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	if next, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(next) {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func (c Common) terminal(files ...any) bool {
	if c.seams.terminal != nil {
		return c.seams.terminal()
	}

	for _, f := range files {
		if !isTerminal(f) {
			return false
		}
	}
	return true
}

type cleanWriter struct {
	w    io.Writer
	tail []byte
}

func (c *cleanWriter) Write(p []byte) (int, error) {
	c.tail = append(c.tail, p...)
	buf := c.tail

	cut := len(buf)
	for i := len(buf) - 1; i >= 0 && i >= len(buf)-utf8.UTFMax; i-- {
		if utf8.RuneStart(buf[i]) {
			if !utf8.FullRune(buf[i:]) {
				cut = i
			}
			break
		}
	}
	c.tail = append([]byte(nil), buf[cut:]...)

	if _, err := io.WriteString(c.w, clean(string(buf[:cut]))); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *cleanWriter) Flush() error {
	tail := c.tail
	c.tail = nil
	_, err := io.WriteString(c.w, clean(string(tail)))
	return err
}

func invisible(r rune) bool {
	return r == 0x200b || r == 0x2060 || r == 0xfeff || r >= 0xe0000 && r <= 0xe007f
}

type errorView struct {
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
	Code    *int   `json:"code,omitempty"`
	Hint    string `json:"hint,omitempty"`
}

func renderError(p printer, err error) {
	v := describeError(err)
	if _, ok := errors.AsType[*existsError](err); ok && p.json {
		v.Hint = ""
	}
	writeError(p, v)
}

func writeError(p printer, v errorView) {
	if p.json {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(struct {
			SchemaVersion int       `json:"schemaVersion"`
			Error         errorView `json:"error"`
		}{schemaVersion, v})
		_, _ = p.err.Write(escapeC1(buf.Bytes()))
		return
	}
	_, _ = fmt.Fprintf(p.err, "error: %s\n", clean(v.Message))
	if v.Hint != "" {
		_, _ = fmt.Fprintf(p.err, "hint: %s\n", v.Hint)
	}
}

var (
	flagQuote     = regexp.MustCompile("`([^`'\\s]*)'")
	requiredNames = regexp.MustCompile("`([^`']+)['`]")
	marshalFlag   = regexp.MustCompile("^invalid argument for flag `([^']*)' \\(expected (\\w+)\\)")
	marshalValue  = regexp.MustCompile(`parsing ("(?:[^"\\]|\\.)*")`)
	choiceFlag    = regexp.MustCompile("^Invalid value `(.*)' for option `([^']*)'. Allowed values are: (.*)$")
	expectedFlag  = regexp.MustCompile("^expected argument for flag `([^']*)'")
)

func usageView(p *flags.Parser, fe *flags.Error) errorView {
	msg := fe.Message
	if name, ok := strings.CutPrefix(msg, "Unknown command `"); ok && fe.Type == flags.ErrUnknownCommand {
		name, _, _ = strings.Cut(name, "'")
		msg = unknownCommand(p, activeCommand(p), name).Error()
	}
	if list, ok := strings.CutPrefix(msg, "Please specify one command of: "); ok {
		msg = "a command is required: " + list
	}
	if parsed := parserMessage(fe); parsed != "" {
		msg = parsed
	}
	msg, _, _ = strings.Cut(msg, ": strconv.")
	msg = flagQuote.ReplaceAllString(lowerFirst(msg), `"$1"`)

	return errorView{Message: msg, Hint: "see `" + commandPath(p, activeCommand(p)) + " --help`"}
}

func parserMessage(fe *flags.Error) string {
	switch fe.Type {
	case flags.ErrRequired:
		if !strings.HasPrefix(fe.Message, "the required ") {
			return ""
		}
		var names []string
		for _, m := range requiredNames.FindAllStringSubmatch(fe.Message, -1) {
			name, _, _ := strings.Cut(m[1], " (")
			names = append(names, flagName(name))
		}
		return "missing " + joinWords(names, "and")
	case flags.ErrMarshal:
		m := marshalFlag.FindStringSubmatch(fe.Message)
		if m == nil {
			return ""
		}
		value := ""
		if v := marshalValue.FindStringSubmatch(fe.Message); v != nil {
			value, _ = strconv.Unquote(v[1])
		}
		return fmt.Sprintf("invalid %s %q: use %s", flagName(m[1]), value, expectedWords(m[2]))
	case flags.ErrInvalidChoice:
		if m := choiceFlag.FindStringSubmatch(fe.Message); m != nil {
			return fmt.Sprintf("invalid %s %q: use %s", flagName(m[2]), m[1], m[3])
		}
	case flags.ErrExpectedArgument:
		if m := expectedFlag.FindStringSubmatch(fe.Message); m != nil {
			return flagName(m[1]) + " needs a value"
		}
	}
	return ""
}

// go-flags names an option with a short form as "-n, --lines"
func flagName(s string) string {
	_, long, ok := strings.Cut(s, ", ")
	if ok {
		return long
	}
	return s
}

func expectedWords(kind string) string {
	switch {
	case strings.HasPrefix(kind, "int"), strings.HasPrefix(kind, "uint"):
		return "a whole number"
	case strings.HasPrefix(kind, "float"):
		return "a number"
	}
	return "a valid " + kind
}

func joinWords(words []string, last string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + last + " " + words[len(words)-1]
}

type hintError struct {
	err  error
	hint string
}

func (e *hintError) Error() string { return e.err.Error() }
func (e *hintError) Unwrap() error { return e.err }

type reachError struct {
	origin string
	err    error
}

func (e *reachError) Error() string { return e.err.Error() }
func (e *reachError) Unwrap() error { return e.err }

func (e *reachError) message() string {
	_, network := errors.AsType[net.Error](e.err)
	if !network && !connRefused(e.err) && !errors.Is(e.err, context.DeadlineExceeded) {
		return "request to " + e.origin + " failed: " + rootCause(e.err)
	}
	return "cannot reach " + e.origin + ": " + reachCause(e.err)
}

func reachCause(err error) string {
	if dns, ok := errors.AsType[*net.DNSError](err); ok {
		if dns.IsTimeout {
			return "timed out"
		}
		return dns.Err
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	if connRefused(err) {
		return "connection refused"
	}
	return rootCause(err)
}

func rootCause(err error) string {
	for errors.Unwrap(err) != nil {
		err = errors.Unwrap(err)
	}
	return err.Error()
}

func describeError(err error) errorView {
	v := describeCause(err)
	if he, ok := errors.AsType[*hintError](err); ok {
		v.Hint = he.hint
	}
	return v
}

func describeCause(err error) errorView {
	if ha, ok := errors.AsType[*hostAuthError](err); ok {
		return describeHostAuth(ha)
	}
	if errors.Is(err, credentials.ErrNotLoggedIn) {
		return errorView{Message: "not logged in", Hint: loginHint}
	}
	if mapped, ok := errors.AsType[*mappedError](err); ok {
		return errorView{Message: mapped.message, Status: mapped.api.Status, Code: &mapped.api.Code}
	}
	if exists, ok := errors.AsType[*existsError](err); ok {
		return errorView{Message: exists.Error(), Hint: "use --force to overwrite"}
	}
	if mismatch, ok := errors.AsType[*serverMismatchError](err); ok {
		return errorView{Message: mismatch.Error(), Hint: "run `desklet login --server=" + mismatch.wanted + "`"}
	}
	if errors.Is(err, credentials.ErrNotWritable) {
		return errorView{
			Message: err.Error(),
			Hint:    "allow writes to that folder (an agent sandbox may block it); do not log in again",
		}
	}
	ae, isAPI := errors.AsType[*agentapi.APIError](err)
	if errors.Is(err, credentials.ErrLoginRequired) || isAPI && ae.Status == http.StatusUnauthorized {
		v := errorView{Message: "the connection was revoked or expired", Hint: loginHint}
		if isAPI {
			v.Status, v.Code = ae.Status, &ae.Code
		}
		return v
	}
	if !isAPI {
		v := errorView{Message: err.Error(), Hint: networkHint(err)}
		if re, ok := errors.AsType[*reachError](err); ok {
			v.Message = re.message()
		}
		return v
	}
	v := errorView{Message: ae.Message, Status: ae.Status, Code: &ae.Code}
	switch {
	case ae.Status == http.StatusForbidden && ae.Code == agentapi.CodeReadMode:
		v.Hint = "this connection can only read: run `desklet login` again and choose Read & add"
	case ae.Status == http.StatusPaymentRequired && ae.Code == agentapi.CodeReadOnly:
		v.Hint = "the account is read-only until the subscription is renewed"
	case ae.Status == http.StatusForbidden && ae.Code == agentapi.CodeLimitReached && ae.Limit != "":
		v.Message = fmt.Sprintf("%s (%s limit: %d)", ae.Message, ae.Limit, ae.Max)
	case ae.Status == http.StatusTooManyRequests:
		v.Message = "rate limited"
		v.Hint = "retry later"
		if ae.RetryAfter > 0 {
			v.Hint = fmt.Sprintf("retry after %d s", int(math.Ceil(ae.RetryAfter.Seconds())))
		}
	case ae.Status == http.StatusNotFound && ae.Code == agentapi.CodeNotFound:
		v.Hint = "check the id with `desklet ls` / `desklet desks`"
	}
	return v
}

func networkHint(err error) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ""
	}

	_, verify := errors.AsType[*tls.CertificateVerificationError](err)
	_, authority := errors.AsType[x509.UnknownAuthorityError](err)
	_, hostname := errors.AsType[x509.HostnameError](err)
	if verify || authority || hostname {
		return "the server's certificate is not trusted: add its CA to the system's trust store " +
			"(on Linux, SSL_CERT_FILE also works)"
	}

	_, dns := errors.AsType[*net.DNSError](err)
	_, op := errors.AsType[*net.OpError](err)
	if dns || op {
		return "check the network and the proxy (HTTPS_PROXY); an agent's sandbox must allow desklet to connect"
	}
	return ""
}
