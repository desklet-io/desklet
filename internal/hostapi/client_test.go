package hostapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hostapi/mocks"
)

type seen struct {
	method, path, query, auth, ctype, raw string
	body                                  map[string]any
}

func newClient(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*Client, *mocks.TokenSourceMock) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(h))
	t.Cleanup(srv.Close)

	tokens := &mocks.TokenSourceMock{
		TokenFunc:   func(context.Context) (string, error) { return "tok1", nil },
		RefreshFunc: func(context.Context, string) (string, error) { return "tok2", nil },
	}
	return New(Opts{BaseURL: srv.URL + "/", Tokens: tokens, UserAgent: "desklet/test"}), tokens
}

func record(t *testing.T, r *http.Request) seen {
	t.Helper()
	s := seen{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"),
		ctype: r.Header.Get("Content-Type")}
	assert.Equal(t, "desklet/test", r.Header.Get("User-Agent"))

	raw, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	if len(raw) > 0 && s.ctype == "application/json" {
		require.NoError(t, json.Unmarshal(raw, &s.body))
	} else {
		s.raw = string(raw)
	}
	return s
}

func TestClient_routes(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 10, 21, 9, 30, 1, 234567000, time.UTC)

	tests := []struct {
		name   string
		call   func(c *Client) (any, error)
		answer string
		want   seen
		result any
	}{
		{
			name: "put state",
			call: func(c *Client) (any, error) {
				return c.PutState(t.Context(), State{Name: "mac", Platform: "macos", OSVersion: "15.1",
					AppVersion: "1.2.0", Protection: "seatbelt", Network: "model", Features: []string{FeatureCopy}, MaxRuns: 2,
					Runtimes: []Runtime{{ID: "claude", Name: "Claude Code", Version: "2.1.305", SignedIn: true,
						Protection: "seatbelt"}},
					Folders: []Folder{{Path: "~/code/app", Label: "app", Git: true, Worktrees: true, Deliver: "pr"}}})
			},
			answer: `{"host":{"id":"hst_1","name":"mac"},"folders":[{"id":"fld_1","path":"~/code/app"}],` +
				`"server":{"version":"v1.4.0","protocol":1,"features":["head"]}}`,
			want: seen{method: http.MethodPut, path: "/api/host/v1/state", body: map[string]any{
				"name": "mac", "platform": "macos", "os_version": "15.1", "app_version": "1.2.0", "protection": "seatbelt",
				"network": "model", "features": []any{"copy"}, "max_runs": 2.0,
				"runtimes": []any{map[string]any{"id": "claude", "name": "Claude Code", "version": "2.1.305",
					"signed_in": true, "protection": "seatbelt", "models": nil, "default_efforts": nil}},
				"folders": []any{map[string]any{"path": "~/code/app", "label": "app", "git": true, "worktrees": true,
					"deliver": "pr"}},
			}},
			result: StateResult{Host: HostRef{ID: "hst_1", Name: "mac"}, Folders: []FolderRef{{ID: "fld_1",
				Path: "~/code/app"}}, Server: Server{Version: "v1.4.0", Protocol: 1, Features: []string{"head"}}},
		},
		{
			name: "sync",
			call: func(c *Client) (any, error) { return c.Sync(t.Context(), 7, 45*time.Second) },
			answer: `{"commands":[{"seq":8,"kind":"cancel","run":"run_1","payload":{"run":"run_1"},` +
				`"created_at":"2026-10-21T09:30:00Z"}],"cursor":8}`,
			want: seen{method: http.MethodGet, path: "/api/host/v1/sync", query: "cursor=7&wait=45"},
			result: SyncResult{Cursor: 8, Commands: []Command{{Seq: 8, Kind: "cancel", Run: "run_1",
				Payload: json.RawMessage(`{"run":"run_1"}`), CreatedAt: time.Date(2026, 10, 21, 9, 30, 0, 0, time.UTC)}}},
		},
		{
			name: "run state",
			call: func(c *Client) (any, error) {
				return c.RunState(t.Context(), "run_1", RunStateReq{State: "finished",
					Usage: map[string]any{"used": 10}, Answer: "Because of X."})
			},
			answer: `{"state":"waiting"}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/state",
				body: map[string]any{"state": "finished", "usage": map[string]any{"used": 10.0}, "answer": "Because of X."}},
			result: "waiting",
		},
		{
			name: "events",
			call: func(c *Client) (any, error) {
				return c.Events(t.Context(), "run_1", []Event{{Seq: 1, Kind: "message",
					Payload: map[string]any{"id": "m1", "text": "hi"}, At: at}})
			},
			answer: `{"stored":1,"dropped":0,"capped":false}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/events", body: map[string]any{
				"events": []any{map[string]any{"seq": 1.0, "kind": "message",
					"payload": map[string]any{"id": "m1", "text": "hi"}, "at": "2026-10-21T09:30:01.234Z"}},
			}},
			result: EventsResult{Stored: 1},
		},
		{
			name: "request",
			call: func(c *Client) (any, error) {
				return c.Request(t.Context(), "run_1", RequestReq{Ref: "p1", Kind: "permission", Title: "Run ls",
					Body: RequestBody{Tool: "execute", Command: "ls",
						Options: []Option{{ID: "allow", Label: "Allow", Kind: "allow_once"}}}})
			},
			answer: `{"id":"req_1","state":"pending"}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/requests", body: map[string]any{
				"ref": "p1", "kind": "permission", "title": "Run ls",
				"body": map[string]any{"tool": "execute", "command": "ls",
					"options": []any{map[string]any{"id": "allow", "label": "Allow", "kind": "allow_once"}}},
			}},
			result: RequestResult{ID: "req_1", State: "pending"},
		},
		{
			name: "changes",
			call: func(c *Client) (any, error) {
				return c.Changes(t.Context(), "run_1", ChangesReq{BaseRevision: "abc123",
					Files: []ChangedFile{{Path: "src/a.go", Status: "modified", LinesAdded: 3, LinesRemoved: 1,
						Flags: []string{"critical_path"}}},
					Signals: []Signal{{Kind: "critical_path", Level: "deep", Detail: "Changes src/a.go",
						Paths: []string{"src/a.go"}}},
					Git: &RunGit{Branches: []string{"master"}, Tips: map[string]string{"master": "abc"}, Head: "master",
						Remote: GitRemote{Name: "origin", GitHub: true}}})
			},
			answer: `{"stored":true}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/changes", body: map[string]any{
				"base_revision": "abc123",
				"files": []any{map[string]any{"path": "src/a.go", "status": "modified", "lines_added": 3.0,
					"lines_removed": 1.0, "flags": []any{"critical_path"}}},
				"signals": []any{map[string]any{"kind": "critical_path", "level": "deep", "detail": "Changes src/a.go",
					"paths": []any{"src/a.go"}}},
				"git": map[string]any{"branches": []any{"master"}, "tips": map[string]any{"master": "abc"},
					"head": "master", "remote": map[string]any{"name": "origin", "github": true}},
			}},
			result: true,
		},
		{
			name:   "changes under off send empty lists, not null",
			call:   func(c *Client) (any, error) { return c.Changes(t.Context(), "run_1", ChangesReq{}) },
			answer: `{"stored":false}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/changes",
				body: map[string]any{"files": []any{}, "signals": []any{}}},
			result: false,
		},
		{
			name: "patch",
			call: func(c *Client) (any, error) {
				return nil, c.PutPatch(t.Context(), "run_1", []byte("diff --git a/x b/x\n"))
			},
			want: seen{method: http.MethodPut, path: "/api/host/v1/runs/run_1/patch", ctype: "text/x-diff",
				raw: "diff --git a/x b/x\n"},
		},
		{
			name: "report",
			call: func(c *Client) (any, error) {
				return c.Report(t.Context(), "run_1", json.RawMessage(`{"schema":1,"asked":"a <b>","summary":"s"}`))
			},
			answer: `{"report":"itm_9"}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/report",
				body: map[string]any{"schema": 1.0, "asked": "a <b>", "summary": "s"}},
			result: "itm_9",
		},
		{
			name: "a copy result",
			call: func(c *Client) (any, error) {
				return c.Copy(t.Context(), "run_1", CopyReq{State: "conflict", Files: []string{"a.txt"}})
			},
			answer: `{"state":"conflict"}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/runs/run_1/copy",
				body: map[string]any{"state": "conflict", "files": []any{"a.txt"}}},
			result: "conflict",
		},
		{
			name: "a delivery step",
			call: func(c *Client) (any, error) {
				return c.DeliveryStep(t.Context(), "dlv_1", StepReq{Step: StepMerge, State: StepDone, MergeSHA: "def",
					FastForward: new(false)})
			},
			answer: `{"state":"working"}`,
			want: seen{method: http.MethodPost, path: "/api/host/v1/deliveries/dlv_1/step",
				body: map[string]any{"step": "merge", "state": "done", "merge_sha": "def", "fast_forward": false}},
			result: "working",
		},
		{
			name: "a conflicted file's version goes as raw bytes",
			call: func(c *Client) (any, error) {
				return nil, c.PutMergeFile(t.Context(), "mrg_1", 2, SideTarget, []byte("\xef\xbb\xbfa\r\n"))
			},
			want: seen{method: http.MethodPut, path: "/api/host/v1/merges/mrg_1/files/2/target",
				ctype: "application/octet-stream", raw: "\xef\xbb\xbfa\r\n"},
		},
		{
			name:   "a resolved file comes back as raw bytes",
			call:   func(c *Client) (any, error) { return c.MergeResult(t.Context(), "mrg_1", 2) },
			answer: "a\r\nb\r\n",
			want:   seen{method: http.MethodGet, path: "/api/host/v1/merges/mrg_1/files/2/result"},
			result: []byte("a\r\nb\r\n"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got seen
			c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				got = record(t, r)
				_, _ = io.WriteString(w, tt.answer)
			})

			res, err := tt.call(c)
			require.NoError(t, err)
			assert.Equal(t, tt.result, res)

			assert.Equal(t, tt.want.method, got.method)
			assert.Equal(t, tt.want.path, got.path)
			assert.Equal(t, tt.want.query, got.query)
			assert.Equal(t, tt.want.body, got.body)
			assert.Equal(t, tt.want.raw, got.raw)
			assert.Equal(t, "Bearer tok1", got.auth)
			if tt.want.ctype != "" {
				assert.Equal(t, tt.want.ctype, got.ctype)
			} else if tt.want.body != nil {
				assert.Equal(t, "application/json", got.ctype)
			}
		})
	}
}

func TestClient_unauthorized(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		accept  string
		wantErr error
		auths   []string
	}{
		{name: "refreshed once and retried", accept: "Bearer tok2", auths: []string{"Bearer tok1", "Bearer tok2"}},
		{name: "a second 401 disconnects", accept: "", wantErr: ErrUnauthorized,
			auths: []string{"Bearer tok1", "Bearer tok2"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var auths []string
			c, tokens := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				auths = append(auths, r.Header.Get("Authorization"))
				if r.Header.Get("Authorization") != tt.accept {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"message":"invalid token","code":9}`)
					return
				}
				_, _ = io.WriteString(w, `{"state":"running"}`)
			})

			_, err := c.RunState(t.Context(), "run_1", RunStateReq{State: "running"})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.auths, auths)
			require.Len(t, tokens.RefreshCalls(), 1)
			assert.Equal(t, "tok1", tokens.RefreshCalls()[0].Rejected)
		})
	}
}

func TestClient_apiError(t *testing.T) {
	t.Parallel()

	c, _ := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"message":"the run has ended","code":25,"retry":"no"}`)
	})

	_, err := c.Request(t.Context(), "run_1", RequestReq{Ref: "p1"})

	var ae *APIError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, &APIError{Status: http.StatusConflict, Code: 25, Message: "the run has ended", Retry: RetryNo,
		RetryAfter: 3 * time.Second}, ae)
}

func TestClient_updateRequired(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header string
		call   func(c *Client) error
		want   string
	}{
		{name: "sync with the minimum", header: " 0.4.0 ", want: "0.4.0",
			call: func(c *Client) error { _, err := c.Sync(t.Context(), 0, 0); return err }},
		{name: "a review route is not a rejection", header: "0.4.0", want: "0.4.0",
			call: func(c *Client) error { _, err := c.Report(t.Context(), "run_1", []byte(`{}`)); return err }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set(MinVersionHeader, tc.header)
				}
				w.WriteHeader(http.StatusUpgradeRequired)
				_, _ = io.WriteString(w, `{"message":"update desklet on this computer","code":30}`)
			})

			err := tc.call(c)

			var ue *UpdateRequiredError
			require.ErrorAs(t, err, &ue)
			assert.Equal(t, tc.want, ue.Minimum, "the minimum comes from the header, never the message")
			assert.NotErrorIs(t, err, ErrRejected)
		})
	}
}

func TestClient_replaced(t *testing.T) {
	t.Parallel()

	var sessions []string
	c, tokens := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		sessions = append(sessions, r.Header.Get(SessionHeader))
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"message":"another computer is signed in as this one","code":39,"retry":"replaced"}`)
	})

	_, err := c.Sync(t.Context(), 0, 0)
	require.ErrorIs(t, err, ErrReplaced)
	require.Len(t, sessions, 1)
	assert.Regexp(t, `^[0-9]{19}-[0-9A-Z]{16}$`, sessions[0])

	_, err = c.PutState(t.Context(), State{})
	require.ErrorIs(t, err, ErrReplaced)
	assert.Len(t, sessions, 1, "a replaced client never calls again, so two processes never take turns")
	assert.Len(t, tokens.TokenCalls(), 1, "nor refreshes the tokens the other process holds")
}

func TestClient_reviewErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{name: "a run that ended", status: http.StatusConflict, body: `{"message":"the task cannot change now","code":25}`,
			wantErr: ErrRunEnded},
		{name: "a rejected field", status: http.StatusBadRequest, body: `{"message":"files: at most 5000","code":4}`,
			wantErr: ErrRejected},
		{name: "a server error stays an API error", status: http.StatusBadGateway, body: `{"message":"down","code":1}`},
		{name: "the server's later outranks the status", status: http.StatusUnprocessableEntity,
			body: `{"message":"busy","code":4,"retry":"later"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})

			errs := []error{
				func() error { _, err := c.Changes(t.Context(), "run_1", ChangesReq{}); return err }(),
				c.PutPatch(t.Context(), "run_1", []byte("diff")),
				func() error { _, err := c.Report(t.Context(), "run_1", json.RawMessage(`{}`)); return err }(),
			}
			for _, err := range errs {
				var ae *APIError
				require.ErrorAs(t, err, &ae)
				assert.Equal(t, tt.status, ae.Status)
				if tt.wantErr != nil {
					assert.ErrorIs(t, err, tt.wantErr)
				} else {
					assert.NotErrorIs(t, err, ErrRunEnded)
					assert.NotErrorIs(t, err, ErrRejected)
				}
			}
			if tt.status == http.StatusBadRequest {
				assert.ErrorContains(t, errs[0], "files: at most 5000")
			}
		})
	}
}

func TestClient_deliveryErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{name: "a delivery that moved on", status: http.StatusConflict,
			body: `{"message":"the delivery is not in a state that allows this","code":25}`, wantErr: ErrNotWaiting},
		{name: "a rejected field", status: http.StatusBadRequest, body: `{"message":"files: 1 to 50","code":4}`,
			wantErr: ErrRejected},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})

			errs := []error{
				func() error { _, err := c.DeliveryStep(t.Context(), "dlv_1", StepReq{}); return err }(),
				func() error { _, err := c.CreateMergeSet(t.Context(), MergeSetReq{}); return err }(),
				c.CompleteMergeSet(t.Context(), "mrg_1"),
			}
			for _, err := range errs {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.NotErrorIs(t, err, ErrRunEnded, "a delivery outlives its run")
			}
		})
	}

	t.Run("a resolved file over 2 MiB is refused", func(t *testing.T) {
		c, _ := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(make([]byte, MaxMergeResult+1))
		})
		_, err := c.MergeResult(t.Context(), "mrg_1", 1)
		require.ErrorContains(t, err, "over 2097152 bytes")
	})
}

func TestClient_Ack(t *testing.T) {
	t.Parallel()

	var batches [][]Ack
	c, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/host/v1/commands/ack", r.URL.Path)
		var body struct{ Acks []Ack }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		batches = append(batches, body.Acks)
		w.WriteHeader(http.StatusNoContent)
	})

	acks := make([]Ack, 230)
	for i := range acks {
		acks[i] = Ack{Seq: int64(i + 1), Result: AckApplied}
	}
	acks[229] = Ack{Seq: 230, Result: AckDropped, Reason: "the run is not active"}
	require.NoError(t, c.Ack(t.Context(), acks))

	require.Len(t, batches, 3)
	assert.Equal(t, []int{100, 100, 30}, []int{len(batches[0]), len(batches[1]), len(batches[2])})
	assert.Equal(t, int64(1), batches[0][0].Seq)
	assert.Equal(t, acks[229], batches[2][29], "the result and its reason travel with the seq")
}

func TestCommand_Decode(t *testing.T) {
	t.Parallel()

	start := `{"run":"run_1","attempt":2,
		"task":{"id":"tsk_1","title":"Fix","instruction":"Fix the bug","from":{"role":"owner","name":"Ann"},
			"start_branch":"dev"},
		"merge":{"delivery":"dlv_1","set":"mrg_1","target":"master","target_sha":"aaa","source_sha":"bbb"},
		"queue":{"id":"que_1","name":"Bugs","instruction":"Be brief"},
		"inputs":["itm_1"],"references":["itm_2"],
		"agent":{"id":"agt_1","name":"Coder","folder":"fld_1","runtime":"claude","options":{"model":"opus"},
			"mode":"append","workLog":"full"},
		"resume":{"session":"ses_1"},"returned":{"comment":"Add a test"}}`

	returned := `{"run":"run_3","returned":{"comment":"","remarks":[
		{"id":"rmk_1","text":"Why here?","from":{"role":"guest","name":"Sam"},
			"anchor":{"type":"lines","path":"src/a.go","side":"new","start":4,"end":6,"quote":"x := 1"}},
		{"id":"rmk_2","text":"And this?","from":{"role":"owner","name":"Ann"},"anchor":{"type":"cell","row":3}},
		{"id":"rmk_3","text":"Bad shape","from":{"role":"owner","name":"Ann"},"anchor":{"type":"step","seq":"two"}}]}}`
	ask := `{"run":"run_4","task":{"id":"tsk_1","title":"Fix"},"about":{"run":"run_1","attempt":2},
		"resume":{"session":"ses_1"},
		"question":{"id":"rmk_4","text":"Why?","anchor":{"type":"report","pointer":"/summary"},
			"from":{"role":"owner","name":"Ann"}},
		"agent":{"id":"agt_1","name":"Coder","folder":"fld_1","runtime":"claude","options":{},"workLog":"report"}}`

	msgAnchor := `{"type":"message","message":"tmg_1","start":2,"end":3,"point":"2.1","lines":"a\nb","quote":"a"}`
	message := `{"run":"run_2","message":{"id":"tmg_2","text":"","from":{"role":"owner","name":"Ann"},"remarks":[
		{"id":"rmk_5","text":"Shorter","from":{"role":"owner","name":"Ann"},"anchor":` + msgAnchor + `},
		{"id":"rmk_6","text":"Why?","from":{"role":"owner","name":"Ann"},"anchor":{"type":"message","message":"tmg_1"}},
		{"id":"rmk_7","text":"Huh","from":{"role":"owner","name":"Ann"},
			"anchor":{"type":"message","message":"tmg_1","start":3,"end":2}}]}}`

	tests := []struct {
		name    string
		cmd     Command
		want    any
		wantErr string
	}{
		{name: "start", cmd: Command{Kind: KindStart, Payload: json.RawMessage(start)}, want: &Start{
			Run: "run_1", Attempt: 2,
			Task: Task{ID: "tsk_1", Title: "Fix", Instruction: "Fix the bug", From: Author{Role: "owner", Name: "Ann"},
				StartBranch: "dev"},
			Merge:  &Merge{Delivery: "dlv_1", Set: "mrg_1", Target: "master", TargetSHA: "aaa", SourceSHA: "bbb"},
			Queue:  &Queue{ID: "que_1", Name: "Bugs", Instruction: "Be brief"},
			Inputs: []string{"itm_1"}, References: []string{"itm_2"},
			Agent: Agent{ID: "agt_1", Name: "Coder", Folder: "fld_1", Runtime: "claude",
				Options: map[string]any{"model": "opus"}, Mode: "append", WorkLog: "full"},
			Resume: &Resume{Session: "ses_1"}, Returned: &Returned{Comment: "Add a test"},
		}},
		{name: "answer", cmd: Command{Kind: KindAnswer,
			Payload: json.RawMessage(`{"run":"run_1","request":"req_1","ref":"p1","answer":{"option":"allow"}}`)},
			want: &Answer{Run: "run_1", Request: "req_1", Ref: "p1", Answer: AnswerValue{Option: "allow"}}},
		{name: "start with returned remarks", cmd: Command{Kind: KindStart, Payload: json.RawMessage(returned)},
			want: &Start{Run: "run_3", Returned: &Returned{Comment: "", Remarks: []Remark{
				{ID: "rmk_1", Text: "Why here?", From: Author{Role: "guest", Name: "Sam"}, Anchor: Anchor{
					Type: AnchorLines, Path: "src/a.go", Side: "new", Start: 4, End: 6, Quote: "x := 1",
					Raw: json.RawMessage(`{"type":"lines","path":"src/a.go","side":"new","start":4,"end":6,"quote":"x := 1"}`)}},
				{ID: "rmk_2", Text: "And this?", From: Author{Role: "owner", Name: "Ann"},
					Anchor: Anchor{Raw: json.RawMessage(`{"type":"cell","row":3}`)}},
				{ID: "rmk_3", Text: "Bad shape", From: Author{Role: "owner", Name: "Ann"},
					Anchor: Anchor{Raw: json.RawMessage(`{"type":"step","seq":"two"}`)}},
			}}}},
		{name: "message with remarks", cmd: Command{Kind: KindMessage, Payload: json.RawMessage(message)},
			want: &Message{Run: "run_2", Message: TaskMessage{ID: "tmg_2", Text: "", From: Author{Role: "owner",
				Name: "Ann"}, Remarks: []Remark{
				{ID: "rmk_5", Text: "Shorter", From: Author{Role: "owner", Name: "Ann"}, Anchor: Anchor{
					Type: AnchorMessage, Message: "tmg_1", Start: 2, End: 3, Point: "2.1", Lines: "a\nb", Quote: "a",
					Raw: json.RawMessage(msgAnchor)}},
				{ID: "rmk_6", Text: "Why?", From: Author{Role: "owner", Name: "Ann"}, Anchor: Anchor{
					Type: AnchorMessage, Message: "tmg_1", Raw: json.RawMessage(`{"type":"message","message":"tmg_1"}`)}},
				{ID: "rmk_7", Text: "Huh", From: Author{Role: "owner", Name: "Ann"}, Anchor: Anchor{
					Raw: json.RawMessage(`{"type":"message","message":"tmg_1","start":3,"end":2}`)}},
			}}}},
		{name: "ask", cmd: Command{Kind: KindAsk, Payload: json.RawMessage(ask)}, want: &Ask{
			Run: "run_4", Task: AskTask{ID: "tsk_1", Title: "Fix"}, About: AskAbout{Run: "run_1", Attempt: 2},
			Resume: Resume{Session: "ses_1"},
			Question: Remark{ID: "rmk_4", Text: "Why?", From: Author{Role: "owner", Name: "Ann"}, Anchor: Anchor{
				Type: AnchorReport, Pointer: "/summary", Raw: json.RawMessage(`{"type":"report","pointer":"/summary"}`)}},
			Agent: Agent{ID: "agt_1", Name: "Coder", Folder: "fld_1", Runtime: "claude",
				Options: map[string]any{}, WorkLog: "report"},
		}},
		{name: "deliver", cmd: Command{Kind: KindDeliver, Payload: json.RawMessage(`{"delivery":"dlv_1",` +
			`"run":"run_1","task":"tsk_1","folder":"fld_1","action":"pr","commit":true,"new_branch":true,` +
			`"source":"desklet/fix-a1b2c3","source_sha":null,"target":"feature/x","message":"Fix",` +
			`"pr":{"title":"Fix","body":"","base":"master"},"done":{"commit":"abc","merge":null,"push":null,` +
			`"pr":null},"resolution":{"set":"mrg_1"},"end":null}`)},
			want: &DeliverCommand{Delivery: "dlv_1", Run: "run_1", Task: "tsk_1", Folder: "fld_1", Action: ActionPR,
				Commit: true, NewBranch: true, Source: "desklet/fix-a1b2c3", Target: "feature/x", Message: "Fix",
				PR: &DeliverPR{Title: "Fix", Base: "master"}, Done: StepsDone{Commit: new("abc")},
				Resolution: &Resolution{Set: "mrg_1"}}},
		{name: "delete branch", cmd: Command{Kind: KindDeleteBranch, Payload: json.RawMessage(`{"delivery":"dlv_1",` +
			`"attempt":2,"folder":"fld_1","branch":"feature/x","sha":"abc","target":"master"}`)},
			want: &DeleteBranchCommand{Delivery: "dlv_1", Attempt: 2, Folder: "fld_1", Branch: "feature/x", Sha: "abc",
				Target: "master"}},
		{name: "remove", cmd: Command{Kind: KindRemove, Payload: json.RawMessage(`{"folder":"fld_1"}`)},
			want: &RemoveCommand{Folder: "fld_1"}},
		{name: "unknown kind", cmd: Command{Seq: 4, Kind: "reboot", Payload: json.RawMessage(`{}`)},
			wantErr: `command 4: unknown command kind "reboot"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.cmd.Decode()
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
