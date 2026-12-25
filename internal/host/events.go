package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/review"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const (
	workLogFull = "full"

	flushEvery      = 250 * time.Millisecond
	batchEvents     = 200
	batchBytes      = 512 << 10
	bufferEvents    = 5000
	bufferBytes     = 8 << 20
	maxMessageText  = 8 << 10
	maxCommandText  = 4 << 10
	maxDescription  = 200
	maxOutputText   = 4 << 10
	maxDiffText     = 6 << 10
	maxReplyText    = 1 << 20
	textSecretDiff  = "[not shown: this file may hold secrets]"
	errorDroppedLog = "Left %d %s out of the work log while Desklet could not be reached."
)

type messagePayload struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type toolPayload struct {
	ID          string         `json:"id"`
	Title       string         `json:"title,omitempty"`
	Kind        string         `json:"kind,omitempty"`
	Status      string         `json:"status,omitempty"`
	Command     string         `json:"command,omitempty"`
	Description string         `json:"description,omitempty"`
	Locations   []toolLocation `json:"locations,omitempty"`
	Diffs       []toolDiff     `json:"diffs,omitempty"`
	Output      string         `json:"output,omitempty"`
	Outside     bool           `json:"outside,omitempty"`
}

type toolLocation struct {
	Path    string `json:"path"`
	Line    *int   `json:"line,omitempty"`
	Outside bool   `json:"outside,omitempty"`
}

type toolDiff struct {
	Path      string  `json:"path"`
	OldText   *string `json:"oldText,omitempty"`
	NewText   string  `json:"newText"`
	Truncated bool    `json:"truncated,omitempty"`
}

type pendingEvent struct {
	ev   hostapi.Event
	size int
}

type events struct {
	api     runAPI
	run     string
	full    bool
	home    string
	every   time.Duration
	backoff time.Duration
	log     *slog.Logger
	kick    chan struct{}

	mu       sync.Mutex
	root     string
	seq      int
	buf      []pendingEvent
	bufBytes int
	sent     int
	msgN     int
	msgID    string
	inMsg    bool
	dropped  int
	capped   bool
	retryAt  time.Time
	retry    backoff
	usage    *acp.Usage
	open     map[string]bool
	pages    map[string]bool
	quiet    bool
	reply    strings.Builder
	lastMsg  strings.Builder

	flushMu sync.Mutex
	gone    func()
}

func newEvents(api runAPI, run, workLog string, base time.Duration, log *slog.Logger) *events {
	home, _ := os.UserHomeDir()
	return &events{
		api: api, run: run, full: workLog == workLogFull, home: home, every: flushEvery, backoff: base, retry: backoff{base: base},
		log:  log,
		kick: make(chan struct{}, 1),
	}
}

func (e *events) setRoot(root string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.root = root
}

func (e *events) update(u acp.Update) {
	e.mu.Lock()
	defer e.mu.Unlock()

	switch u := u.(type) {
	case acp.MessageChunk:
		e.chunk(u)
	case acp.ToolCall:
		e.inMsg = false
		e.track(u.ID, cmp.Or(u.Status, "pending"))
		e.push("tool", e.tool(u))
	case acp.ToolCallUpdate:
		e.inMsg = false
		e.track(u.ID, u.Status)
		e.push("tool", e.tool(acp.ToolCall(u)))
	case acp.Plan:
		e.inMsg = false
		e.push("plan", u)
	case acp.Usage:
		e.inMsg = false
		e.usage = &u
		e.push("usage", u)
	}
}

const maxOpenTools = 1024

func (e *events) track(id, status string) {
	switch status {
	case "pending", "in_progress":
		if e.open == nil {
			e.open = map[string]bool{}
		}
		if len(e.open) < maxOpenTools {
			e.open[id] = true
		}
	case "completed", "failed":
		delete(e.open, id)
	}
}

func (e *events) startTurn(quiet bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.quiet = quiet
	e.reply.Reset()
	e.lastMsg.Reset()
}

func (e *events) replyText() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reply.String()
}

func (e *events) lastMessage() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastMsg.String()
}

func (e *events) endTurn() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.open = nil
	e.pages = nil
}

func (e *events) toolsOpen() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.open) > 0
}

func (e *events) chunk(u acp.MessageChunk) {
	text := u.Content.Text
	if u.Content.Type == "image" {
		text = "[an image]"
	}

	if !e.inMsg || u.MessageID != e.msgID {
		e.msgN++
		e.inMsg = true
		e.msgID = u.MessageID
		e.lastMsg.Reset()
		if e.reply.Len() > 0 && e.reply.Len()+2 <= maxReplyText {
			e.reply.WriteString("\n\n")
		}
	}
	if e.reply.Len()+len(text) <= maxReplyText {
		e.reply.WriteString(text)
		e.lastMsg.WriteString(text)
	}
	if e.quiet {
		return
	}
	id := "m" + strconv.Itoa(e.msgN)

	if n := len(e.buf); n > e.sent && e.buf[n-1].ev.Kind == "message" {
		last := &e.buf[n-1]
		if p, ok := last.ev.Payload.(*messagePayload); ok && p.ID == id && len(p.Text)+len(text) <= maxMessageText {
			p.Text += text
			size := eventSize(last.ev)
			if e.bufBytes+size-last.size <= bufferBytes {
				e.bufBytes += size - last.size
				last.size = size
				return
			}
			p.Text = p.Text[:len(p.Text)-len(text)]
		}
	}
	e.push("message", &messagePayload{ID: id, Text: text})
}

func (e *events) tool(u acp.ToolCall) toolPayload {
	p := toolPayload{ID: u.ID, Title: review.Redact(e.toolTitle(u)), Kind: u.Kind, Status: u.Status,
		Command: clipBytes(review.Redact(command(u.RawInput)), maxCommandText)}

	desc := ""
	if u.Kind == "execute" {
		desc = commandDescription(u.RawInput)
		p.Description = clipBytes(review.Redact(desc), maxDescription)
	}

	for _, l := range u.Locations {
		path, outside := e.path(l.Path)
		p.Locations = append(p.Locations, toolLocation{Path: path, Line: l.Line, Outside: outside})
		p.Outside = p.Outside || outside
	}

	for _, c := range u.Content {
		switch {
		case c.Type == "diff":
			path, outside := e.path(c.Path)
			newText, oldText := diffTexts(path, c.NewText, c.OldText)
			d := toolDiff{Path: path, NewText: clipBytes(newText, maxDiffText)}
			d.Truncated = len(d.NewText) < len(newText)
			if oldText != nil {
				old := clipBytes(*oldText, maxDiffText)
				d.OldText = &old
				d.Truncated = d.Truncated || len(old) < len(*oldText)
			}
			p.Diffs = append(p.Diffs, d)
			p.Outside = p.Outside || outside
		case c.Type == "content" && c.Content != nil && c.Content.Type == "text" && p.Output == "":
			if desc != "" && strings.TrimSpace(c.Content.Text) == desc {
				continue
			}
			p.Output = clipBytes(review.Redact(c.Content.Text), maxOutputText)
		}
	}
	return p
}

func diffTexts(path, newText string, oldText *string) (shownNew string, shownOld *string) {
	if review.SecretFile(path) {
		hidden := textSecretDiff
		if oldText == nil {
			return hidden, nil
		}
		return hidden, &hidden
	}

	newText = review.Redact(newText)
	if oldText == nil {
		return newText, nil
	}
	old := review.Redact(*oldText)
	return newText, &old
}

var readPageTitles = []string{"mcp__" + runtimes.MCPServer + "__read_page", "mcp." + runtimes.MCPServer + ".read_page"}

func (e *events) toolTitle(u acp.ToolCall) string {
	if slices.Contains(readPageTitles, u.Title) && len(e.pages) < maxOpenTools {
		if e.pages == nil {
			e.pages = map[string]bool{}
		}
		e.pages[u.ID] = true
	}
	if !e.pages[u.ID] {
		return u.Title
	}
	if u.Status == "completed" || u.Status == "failed" {
		delete(e.pages, u.ID)
	}
	return cmp.Or(pageTitle(u.RawInput), u.Title)
}

func pageTitle(raw json.RawMessage) string {
	var in struct {
		URL       string `json:"url"`
		Arguments struct {
			URL string `json:"url"`
		} `json:"arguments"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	url := cmp.Or(in.URL, in.Arguments.URL)
	if url == "" {
		return ""
	}
	return clipBytes(review.Redact("read_page "+url), maxCommandText)
}

func command(raw json.RawMessage) string {
	var in struct {
		Command json.RawMessage `json:"command"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.Command) == 0 {
		return ""
	}

	var s string
	if json.Unmarshal(in.Command, &s) == nil {
		return s
	}
	var parts []string
	if json.Unmarshal(in.Command, &parts) == nil {
		return strings.Join(parts, " ")
	}
	return ""
}

func commandDescription(raw json.RawMessage) string {
	var in struct {
		Description        string `json:"description"`
		CommandDescription string `json:"command_description"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	return strings.TrimSpace(cmp.Or(in.Description, in.CommandDescription))
}

func (e *events) path(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(e.root, p)
	}

	if rel, ok := display.Under(e.root, p); ok {
		return rel, false
	}
	if short, ok := display.HomePath(e.home, p); ok {
		return short, true
	}
	return p, true
}

func (e *events) location(p string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.path(p)
}

func (e *events) status(text string) {
	e.add("status", map[string]string{"text": text})
}

func (e *events) error(text string) {
	e.add("error", map[string]string{"text": text})
}

func (e *events) add(kind string, payload any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inMsg = false
	e.push(kind, payload)
}

func (e *events) push(kind string, payload any) {
	if !e.full || e.capped {
		return
	}
	e.noteDropped()

	ev := hostapi.Event{Seq: e.seq + 1, Kind: kind, Payload: payload, At: time.Now()}
	size := eventSize(ev)
	if len(e.buf) >= bufferEvents || e.bufBytes+size > bufferBytes {
		e.dropped++
		return
	}
	e.append(ev, size)

	if len(e.buf)-e.sent >= batchEvents || e.bufBytes >= batchBytes {
		select {
		case e.kick <- struct{}{}:
		default:
		}
	}
}

func (e *events) append(ev hostapi.Event, size int) {
	e.seq = ev.Seq
	e.buf = append(e.buf, pendingEvent{ev: ev, size: size})
	e.bufBytes += size
}

func (e *events) noteDropped() {
	if e.dropped == 0 || len(e.buf)+1 >= bufferEvents {
		return
	}

	noun := "updates"
	if e.dropped == 1 {
		noun = "update"
	}
	ev := hostapi.Event{Seq: e.seq + 1, Kind: "error", At: time.Now(),
		Payload: map[string]string{"text": fmt.Sprintf(errorDroppedLog, e.dropped, noun)}}
	if size := eventSize(ev); e.bufBytes+size <= bufferBytes {
		e.append(ev, size)
		e.dropped = 0
	}
}

func eventSize(ev hostapi.Event) int {
	b, err := hostapi.Marshal(ev)
	if err != nil {
		return 0
	}
	return len(b) + 1
}

func (e *events) lastUsage() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.usage == nil {
		return nil
	}

	out := map[string]any{"used": e.usage.Used, "size": e.usage.Size}
	if e.usage.Cost != nil {
		out["cost"] = map[string]any{"amount": e.usage.Cost.Amount, "currency": e.usage.Cost.Currency}
	}
	return out
}

func (e *events) loop(ctx context.Context) {
	if !e.full {
		return
	}
	t := time.NewTicker(e.every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-e.kick:
		}

		e.flushMu.Lock()
		if e.due() {
			e.sendAll(ctx)
		}
		e.flushMu.Unlock()
	}
}

func (e *events) due() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.buf) > 0 && !time.Now().Before(e.retryAt)
}

func (e *events) sendAll(ctx context.Context) {
	for {
		more, err := e.send(ctx)
		if err != nil {
			e.mu.Lock()
			e.retryAt = time.Now().Add(e.retry.next(err))
			e.mu.Unlock()
			e.log.DebugContext(ctx, "could not post run events", "err", err)
			return
		}
		if !more {
			return
		}
	}
}

func (e *events) flush(ctx context.Context) {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()

	b := backoff{base: e.backoff}
	for {
		more, err := e.send(ctx)
		switch {
		case err == nil && !more:
			return
		case err == nil:
			b.reset()
			continue
		case isDisconnect(err), mustStop(err):
			e.log.WarnContext(ctx, "could not post run events", "err", err)
			return
		}

		if !sleep(ctx, b.next(err)) {
			return
		}
	}
}

func (e *events) send(ctx context.Context) (bool, error) {
	e.mu.Lock()
	n, size := 0, 0
	for n < len(e.buf) && n < batchEvents && (n == 0 || size+e.buf[n].size <= batchBytes) {
		size += e.buf[n].size
		n++
	}
	batch := make([]hostapi.Event, n)
	for i := range n {
		batch[i] = e.buf[i].ev
	}
	e.sent = max(e.sent, n)
	e.mu.Unlock()
	if n == 0 {
		return false, nil
	}

	res, err := e.api.Events(ctx, e.run, batch)

	e.mu.Lock()
	defer e.mu.Unlock()

	if err != nil && eventsRetry(err) {
		return false, err
	}
	if err != nil {
		e.log.WarnContext(ctx, "Desklet refused run events", "count", n, "err", err)
	}

	e.buf = e.buf[n:]
	e.bufBytes -= size
	e.sent -= n
	e.retryAt = time.Time{}
	e.retry.reset()
	var ae *hostapi.APIError
	notFound := errors.As(err, &ae) && ae.Status == http.StatusNotFound
	if res.Capped || notFound {
		e.capped = true
		e.buf, e.bufBytes, e.sent = nil, 0, 0
		if notFound && e.gone != nil {
			e.gone()
		}
		return false, nil
	}
	e.noteDropped()
	return len(e.buf) > 0, nil
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
