package acptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type turn struct {
	a       *agent
	ctx     context.Context
	id      string
	session *session
	calls   int
	asked   chan message
	askID   json.RawMessage
	stop    string

	answerMode string
}

type promptParams struct {
	SessionID string `json:"sessionId"`
	Prompt    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"prompt"`
}

func (a *agent) startPrompt(parent context.Context, msg message) {
	var p promptParams
	_ = json.Unmarshal(msg.Params, &p)

	a.mu.Lock()
	s := a.sessions[p.SessionID]
	ctx, cancel := context.WithCancel(parent)
	a.cancels[p.SessionID] = cancel
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			delete(a.cancels, p.SessionID)
			a.mu.Unlock()
			cancel()
		}()
		a.prompt(ctx, msg.ID, p, s)
	}()
}

func (a *agent) prompt(ctx context.Context, id json.RawMessage, p promptParams, s *session) {
	if s == nil {
		a.reply(id, nil, &rpcError{Code: codeInvalidParams, Message: "unknown session"})
		return
	}

	var text strings.Builder
	for _, block := range p.Prompt {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}

	a.record(text.String(), s)

	lines := script(text.String())
	if lines == nil {
		lines = a.popThen(s.cwd)
	}
	if lines == nil {
		first, _, _ := strings.Cut(text.String(), "\n")
		lines = []string{"say " + first}
	}

	t := &turn{a: a, ctx: ctx, id: p.SessionID, session: s}
	err := t.run(lines)

	var rpcErr *rpcError
	switch {
	case errors.As(err, &rpcErr):
		a.reply(id, nil, rpcErr)
	case err != nil:
		a.reply(id, nil, &rpcError{Code: codeInternalError, Message: err.Error()})
	case ctx.Err() != nil:
		a.reply(id, map[string]string{"stopReason": "cancelled"}, nil)
	case t.stop != "":
		a.reply(id, map[string]string{"stopReason": t.stop}, nil)
	default:
		a.reply(id, map[string]string{"stopReason": "end_turn"}, nil)
	}
}

func script(text string) []string {
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "#fake "); ok {
			lines = append(lines, rest)
		}
	}
	return lines
}

func (a *agent) record(text string, s *session) {
	dir := os.Getenv("FAKE_ACP_RECORD")
	if dir == "" {
		return
	}

	a.mu.Lock()
	mode, call, sets := s.mode, s.call, strings.Join(s.sets, " ")
	a.mu.Unlock()

	a.fileMu.Lock()
	defer a.fileMu.Unlock()
	entries, _ := os.ReadDir(dir)
	name := filepath.Join(dir, strconv.Itoa(len(entries)+1)+".txt")
	_ = os.WriteFile(name, []byte("call: "+call+"\nmode: "+mode+"\nset: "+sets+"\n\n"+text), 0o600)
}

func thenPath(cwd string) string { return filepath.Join(cwd, ".fakeacp", "then.jsonl") }

func (a *agent) pushThen(cwd, line string) error {
	a.fileMu.Lock()
	defer a.fileMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(thenPath(cwd)), 0o700); err != nil {
		return fmt.Errorf("then: %w", err)
	}
	f, err := os.OpenFile(thenPath(cwd), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("then: %w", err)
	}
	defer f.Close()

	data, _ := json.Marshal(line)
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("then: %w", err)
	}
	return nil
}

func (a *agent) popThen(cwd string) []string {
	a.fileMu.Lock()
	defer a.fileMu.Unlock()

	data, err := os.ReadFile(thenPath(cwd))
	if err != nil {
		return nil
	}
	first, rest, _ := strings.Cut(string(data), "\n")
	var line string
	if json.Unmarshal([]byte(first), &line) != nil {
		return nil
	}
	if err := os.WriteFile(thenPath(cwd), []byte(rest), 0o600); err != nil {
		return nil
	}
	return []string{line}
}

var errEndScript = errors.New("end of script")

type action func(t *turn, arg string, rest []string) error

var actions = map[string]action{
	"say":   plain((*turn).say),
	"think": plain(func(t *turn, arg string) { t.update("agent_thought_chunk", map[string]any{"content": textBlock(arg)}) }),
	"tool":  plain(func(t *turn, arg string) { t.complete(t.toolCall(map[string]any{"title": arg, "kind": "other"})) }),
	"run": plain(func(t *turn, arg string) {
		t.complete(t.toolCall(map[string]any{"title": arg, "kind": "execute", "rawInput": map[string]string{"command": arg}}))
	}),
	"edit":     checked((*turn).edit),
	"delete":   checked((*turn).remove),
	"rename":   checked((*turn).rename),
	"commit":   checked((*turn).commit),
	"restore":  checked(func(t *turn, arg string) error { return t.git("checkout", "HEAD~1", "--", arg) }),
	"then":     checked(func(t *turn, arg string) error { return t.a.pushThen(t.session.cwd, arg) }),
	"ask":      func(t *turn, arg string, rest []string) error { return t.ask(arg, withdrawLater(rest)) },
	"withdraw": checked(func(t *turn, _ string) error { return t.withdraw() }),
	"mcp":      checked((*turn).mcp),
	"plan":     plain((*turn).plan),
	"usage":    checked((*turn).usage),
	"env":      plain((*turn).env),
	"pwd":      plain(func(t *turn, _ string) { t.say(t.session.cwd) }),
	"read":     plain((*turn).read),
	"write":    plain((*turn).write),
	"link":     plain((*turn).link),
	"fetch":    plain((*turn).fetch),
	"exec":     plain((*turn).exec),
	"model":    plain(func(t *turn, _ string) { t.model() }),
	"mode":     plain(func(t *turn, _ string) { t.say("mode " + t.answerMode) }),
	"child":    checked(func(t *turn, _ string) error { return t.child() }),
	"wait":     plain(func(t *turn, _ string) { <-t.ctx.Done() }),
	"sleep":    checked((*turn).sleep),
	"until":    plain((*turn).until),
	"fail": checked(func(_ *turn, arg string) error {
		return &rpcError{Code: codeInternalError, Message: "Internal error", Data: map[string]string{"message": arg}}
	}),
	"stop": checked(func(t *turn, arg string) error {
		t.stop = arg
		return errEndScript
	}),
	"exit": plain(func(t *turn, arg string) {
		code, _ := strconv.Atoi(arg)
		t.a.opts.Exit(code)
	}),
}

func plain(f func(t *turn, arg string)) action {
	return func(t *turn, arg string, _ []string) error {
		f(t, arg)
		return nil
	}
}

func checked(f func(t *turn, arg string) error) action {
	return func(t *turn, arg string, _ []string) error { return f(t, arg) }
}

func (t *turn) run(lines []string) error {
	for i, line := range lines {
		if t.ctx.Err() != nil {
			return nil
		}

		verb, arg, _ := strings.Cut(line, " ")
		act, ok := actions[verb]
		if !ok {
			return fmt.Errorf("unknown fake action %q", verb)
		}

		err := act(t, arg, lines[i+1:])
		if errors.Is(err, errEndScript) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func withdrawLater(rest []string) bool {
	for _, line := range rest {
		if line == "withdraw" {
			return true
		}
	}
	return false
}

func textBlock(text string) map[string]string {
	return map[string]string{"type": "text", "text": text}
}

func (t *turn) update(variant string, fields map[string]any) {
	fields["sessionUpdate"] = variant
	t.a.update(t.id, fields)
}

func (t *turn) say(text string) {
	runes := []rune(text)
	for i := 0; i < len(runes); i += 3 {
		end := min(i+3, len(runes))
		t.update("agent_message_chunk", map[string]any{"content": textBlock(string(runes[i:end]))})
	}
}

func (t *turn) toolCall(fields map[string]any) string {
	t.calls++
	id := fmt.Sprintf("call_%d", t.calls)
	fields["toolCallId"] = id
	fields["status"] = "pending"
	t.update("tool_call", fields)
	return id
}

func (t *turn) complete(id string) {
	t.update("tool_call_update", map[string]any{"toolCallId": id, "status": "completed"})
}

func (t *turn) edit(arg string) error {
	rel, text, _ := strings.Cut(arg, " ")
	path := rel
	if !filepath.IsAbs(path) {
		path = filepath.Join(t.session.cwd, rel)
	}

	diff := map[string]any{"type": "diff", "path": path, "oldText": nil, "newText": text}
	if old, err := os.ReadFile(path); err == nil {
		diff["oldText"] = string(old)
	}

	id := t.toolCall(map[string]any{
		"title":     "Edit " + rel,
		"kind":      "edit",
		"content":   []any{diff},
		"locations": []map[string]string{{"path": path}},
	})
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return fmt.Errorf("edit %s: %w", rel, err)
	}
	t.complete(id)
	return nil
}

func (t *turn) remove(rel string) error {
	path := t.abs(rel)
	id := t.toolCall(map[string]any{
		"title":     "Delete " + rel,
		"kind":      "delete",
		"locations": []map[string]string{{"path": path}},
	})
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("delete %s: %w", rel, err)
	}
	t.complete(id)
	return nil
}

func (t *turn) rename(arg string) error {
	oldRel, newRel, _ := strings.Cut(arg, " ")
	oldPath, newPath := t.abs(oldRel), t.abs(newRel)
	id := t.toolCall(map[string]any{
		"title":     "Move " + oldRel + " to " + newRel,
		"kind":      "move",
		"locations": []map[string]string{{"path": oldPath}, {"path": newPath}},
	})
	if err := os.MkdirAll(filepath.Dir(newPath), 0o750); err != nil {
		return fmt.Errorf("rename %s: %w", oldRel, err)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return fmt.Errorf("rename %s: %w", oldRel, err)
	}
	t.complete(id)
	return nil
}

func (t *turn) commit(message string) error {
	if err := t.git("add", "-A"); err != nil {
		return err
	}
	if err := t.git("commit", "-q", "-m", message); err != nil {
		return err
	}

	out, err := exec.CommandContext(t.ctx, "git", "-C", t.session.cwd, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	t.say("committed " + strings.TrimSpace(string(out)))
	return nil
}

func (t *turn) git(args ...string) error {
	out, err := exec.CommandContext(t.ctx, "git", append([]string{"-C", t.session.cwd}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (t *turn) ask(title string, later bool) error {
	t.calls++
	params := map[string]any{
		"sessionId": t.id,
		"toolCall":  map[string]any{"toolCallId": fmt.Sprintf("call_%d", t.calls), "title": title, "status": "pending"},
		"options": []map[string]string{
			{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
		},
	}
	t.askID, t.asked = t.a.request("session/request_permission", params, t.session)
	if later {
		return nil
	}
	return t.awaitPermission()
}

func (t *turn) withdraw() error {
	if t.asked == nil {
		return errors.New("withdraw: no pending permission request")
	}
	t.a.notify("$/cancel_request", map[string]json.RawMessage{"requestId": t.askID})
	return t.awaitPermission()
}

func (t *turn) awaitPermission() error {
	var reply message
	select {
	case reply = <-t.asked:
	case <-t.ctx.Done():
		return nil
	}
	t.asked = nil
	t.answerMode = reply.mode

	if reply.Error != nil {
		return fmt.Errorf("permission: %s", reply.Error.Message)
	}

	var res struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(reply.Result, &res); err != nil {
		return fmt.Errorf("permission: %w", err)
	}

	switch {
	case res.Outcome.Outcome == "cancelled":
		t.say("cancelled")
	case res.Outcome.OptionID == "allow":
		t.say("allowed")
	default:
		t.say("rejected")
	}
	return nil
}

func (t *turn) mcp(arg string) error {
	tool, rawArgs, _ := strings.Cut(arg, " ")
	if len(t.session.servers) == 0 {
		return errors.New("mcp: the session has no MCP server")
	}
	srv := t.session.servers[0]

	var args map[string]any
	if strings.TrimSpace(rawArgs) != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			return fmt.Errorf("mcp arguments: %w", err)
		}
	}

	transport := &mcp.StreamableClientTransport{
		Endpoint:             srv.URL,
		HTTPClient:           &http.Client{Transport: headerTransport(srv.Headers)},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-acp", Version: "1.0.0"}, nil)
	cs, err := client.Connect(t.ctx, transport, nil)
	if err != nil {
		return fmt.Errorf("mcp connect: %w", err)
	}
	defer cs.Close()

	res, err := cs.CallTool(t.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return fmt.Errorf("mcp %s: %w", tool, err)
	}

	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	t.say(text.String())
	return nil
}

type headerTransport []httpHeader

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for _, hdr := range h {
		req.Header.Set(hdr.Name, hdr.Value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (t *turn) plan(arg string) {
	var entries []map[string]string
	for content := range strings.SplitSeq(arg, "|") {
		entries = append(entries, map[string]string{"content": content, "priority": "medium", "status": "pending"})
	}
	t.update("plan", map[string]any{"entries": entries})
}

func (t *turn) usage(arg string) error {
	usedText, sizeText, _ := strings.Cut(arg, " ")
	used, err := strconv.ParseInt(usedText, 10, 64)
	if err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	t.update("usage_update", map[string]any{"used": used, "size": size})
	return nil
}

func (t *turn) env(name string) {
	if value, ok := os.LookupEnv(name); ok {
		t.say(name + "=" + value)
		return
	}
	t.say(name + " unset")
}

func (t *turn) abs(path string) string {
	path = os.ExpandEnv(path)
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(t.session.cwd, path)
}

func (t *turn) read(path string) {
	data, err := os.ReadFile(t.abs(path))
	if err != nil {
		t.say("read failed: " + err.Error())
		return
	}
	t.say("read " + string(data))
}

func (t *turn) write(arg string) {
	path, text, _ := strings.Cut(arg, " ")
	if err := os.WriteFile(t.abs(path), []byte(text), 0o600); err != nil {
		t.say("write failed: " + err.Error())
		return
	}
	t.say("wrote " + path)
}

func (t *turn) link(arg string) {
	target, path, _ := strings.Cut(arg, " ")
	if err := os.Symlink(target, t.abs(path)); err != nil {
		t.say("link failed: " + err.Error())
		return
	}
	t.say("linked " + path)
}

func (t *turn) until(path string) {
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (t *turn) fetch(url string) {
	ctx, cancel := context.WithTimeout(t.ctx, time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		t.say("fetch failed: " + err.Error())
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.say("fetch failed: " + err.Error())
		return
	}
	_ = resp.Body.Close()
	t.say("fetch " + strconv.Itoa(resp.StatusCode))
}

func (t *turn) exec(command string) {
	cmd := exec.CommandContext(t.ctx, "sh", "-c", command)
	cmd.Dir = t.session.cwd
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.say("exec failed: " + err.Error() + ": " + strings.TrimSpace(string(out)))
		return
	}
	t.say("exec " + strings.TrimSpace(string(out)))
}

func (t *turn) model() {
	ctx, cancel := context.WithTimeout(t.ctx, time.Minute)
	defer cancel()

	//nolint:gosec // the forwarder URL the host gave the fake agent
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv("FAKE_ACP_MODEL_URL")+"/v1/messages",
		strings.NewReader(`{"model":"fake"}`))
	if err != nil {
		t.say("model failed: " + err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", os.Getenv("FAKE_ACP_MODEL_KEY"))
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the forwarder URL the host gave the fake agent
	if err != nil {
		t.say("model failed: " + err.Error())
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	t.say("model " + strconv.Itoa(resp.StatusCode) + " " + strings.TrimSpace(string(body)))
}

func (t *turn) child() error {
	if t.a.opts.Spawn == nil {
		return errors.New("child: no spawner")
	}
	pid, err := t.a.opts.Spawn(t.session.cwd)
	if err != nil {
		return fmt.Errorf("child: %w", err)
	}
	return WritePID(t.session.cwd, pid)
}

func (t *turn) sleep(arg string) error {
	d, err := time.ParseDuration(arg)
	if err != nil {
		return fmt.Errorf("sleep: %w", err)
	}

	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.ctx.Done():
	}
	return nil
}
