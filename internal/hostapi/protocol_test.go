package hostapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hostapi/mocks"
	"github.com/desklet-io/desklet/internal/report"
)

var (
	documentedRoute = regexp.MustCompile("^\\| `((?:GET|PUT|POST|DELETE|PATCH) /[^`]*)` \\|")
	documentedAgent = regexp.MustCompile("\\| `User-Agent` \\| request \\| `([^`]+)`")
	documentedLimit = regexp.MustCompile(`^\| ([^|]+?) \| (\d+) (bytes|KiB|MiB|seconds)?`)
	idSegments      = []struct {
		re   *regexp.Regexp
		with string
	}{
		{regexp.MustCompile(`^/runs/[^/]+/`), "/runs/{run}/"},
		{regexp.MustCompile(`^(/runs/\{run\}/requests/)[^/]+/`), "${1}{ref}/"},
		{regexp.MustCompile(`^/deliveries/[^/]+/`), "/deliveries/{delivery}/"},
		{regexp.MustCompile(`^/merges/[^/]+/files/[^/]+/`), "/merges/{set}/files/{n}/"},
		{regexp.MustCompile(`^/merges/[^/]+/`), "/merges/{set}/"},
		{regexp.MustCompile(`^(/merges/\{set\}/files/\{n\}/)(base|target|source)$`), "${1}{side}"},
	}
)

func TestProtocol_routes(t *testing.T) {
	t.Parallel()

	doc := readProtocol(t)
	_, section, ok := strings.Cut(doc, "\n### Routes\n")
	require.True(t, ok, "docs/protocol.md has no routes section")
	section, _, _ = strings.Cut(section, "\n## ")

	documented := map[string]bool{}
	for line := range strings.Lines(section) {
		if m := documentedRoute.FindStringSubmatch(line); m != nil {
			require.NotContains(t, documented, m[1], "route %q is listed twice", m[1])
			documented[m[1]] = true
		}
	}

	var mu sync.Mutex
	called := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, basePath)
		for _, seg := range idSegments {
			path = seg.re.ReplaceAllString(path, seg.with)
		}
		mu.Lock()
		called[r.Method+" "+path] = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)

	tokens := &mocks.TokenSourceMock{TokenFunc: func(context.Context) (string, error) { return "tok", nil }}
	c := New(Opts{BaseURL: srv.URL, Tokens: tokens})
	ctx := t.Context()

	calls := map[string]func() error{
		"PutState":     func() error { _, err := c.PutState(ctx, State{}); return err },
		"Sync":         func() error { _, err := c.Sync(ctx, 0, 0); return err },
		"Ack":          func() error { return c.Ack(ctx, []Ack{{Seq: 1, Result: AckApplied}}) },
		"RunState":     func() error { _, err := c.RunState(ctx, "run_1", RunStateReq{}); return err },
		"Events":       func() error { _, err := c.Events(ctx, "run_1", nil); return err },
		"Request":      func() error { _, err := c.Request(ctx, "run_1", RequestReq{}); return err },
		"Withdraw":     func() error { _, err := c.Withdraw(ctx, "run_1", "p1"); return err },
		"Changes":      func() error { _, err := c.Changes(ctx, "run_1", ChangesReq{}); return err },
		"PutPatch":     func() error { return c.PutPatch(ctx, "run_1", []byte("diff")) },
		"Report":       func() error { _, err := c.Report(ctx, "run_1", json.RawMessage(`{}`)); return err },
		"Copy":         func() error { _, err := c.Copy(ctx, "run_1", CopyReq{}); return err },
		"DeliveryStep": func() error { _, err := c.DeliveryStep(ctx, "dlv_1", StepReq{}); return err },
		"PullRequest":  func() error { return c.PullRequest(ctx, "dlv_1", PRReport{}) },
		"SourceDeleted": func() error {
			_, err := c.SourceDeleted(ctx, "dlv_1", SourceDeleteReq{})
			return err
		},
		"CreateMergeSet":   func() error { _, err := c.CreateMergeSet(ctx, MergeSetReq{}); return err },
		"PutMergeFile":     func() error { return c.PutMergeFile(ctx, "mrg_1", 1, SideBase, []byte("x")) },
		"CompleteMergeSet": func() error { return c.CompleteMergeSet(ctx, "mrg_1") },
		"MergeResolution":  func() error { _, err := c.MergeResolution(ctx, "mrg_1"); return err },
		"MergeResult":      func() error { _, err := c.MergeResult(ctx, "mrg_1", 1); return err },
	}

	ct := reflect.TypeFor[*Client]()
	for i := range ct.NumMethod() {
		name := ct.Method(i).Name
		call, ok := calls[name]
		require.True(t, ok, "Client.%s is not called here, so its route is not checked against docs/protocol.md", name)
		require.NoError(t, call(), name)
	}

	assert.Equal(t, documented, called, "docs/protocol.md routes differ from the client's")
}

func TestProtocol_userAgent(t *testing.T) {
	t.Parallel()

	m := documentedAgent.FindStringSubmatch(readProtocol(t))
	require.NotNil(t, m, "docs/protocol.md documents no User-Agent")
	want := strings.NewReplacer("<version>", "0.4.0", "<goos>", runtime.GOOS, "<goarch>", runtime.GOARCH).Replace(m[1])

	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	tokens := &mocks.TokenSourceMock{TokenFunc: func(context.Context) (string, error) { return "tok", nil }}
	c := New(Opts{BaseURL: srv.URL, Tokens: tokens, UserAgent: UserAgent("0.4.0")})
	require.NoError(t, c.Ack(t.Context(), []Ack{{Seq: 1, Result: AckApplied}}))

	assert.Equal(t, want, got)
}

func TestProtocol_limits(t *testing.T) {
	t.Parallel()

	_, section, ok := strings.Cut(readProtocol(t), "\n### Limits\n")
	require.True(t, ok, "docs/protocol.md has no limits section")
	section, _, _ = strings.Cut(section, "\n## ")

	units := map[string]int{"": 1, "bytes": 1, "seconds": 1, "KiB": 1 << 10, "MiB": 1 << 20}
	documented := map[string]int{}
	for line := range strings.Lines(section) {
		if m := documentedLimit.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[2])
			require.NoError(t, err)
			documented[m[1]] = n * units[m[3]]
		}
	}

	assert.Equal(t, map[string]int{
		"`PUT /state` body":                                MaxStateBody,
		"`GET /sync` `wait`":                               MaxSyncWait,
		"commands per sync":                                MaxSyncCommands,
		"`POST /commands/ack` body":                        MaxAckBody,
		"acks per call":                                    MaxAcks,
		"`POST /runs/{run}/state` body":                    MaxRunStateBody,
		"`POST /runs/{run}/events` body":                   MaxEventsBody,
		"events per call":                                  MaxEvents,
		"`POST /runs/{run}/requests` body":                 MaxRequestBody,
		"`POST /runs/{run}/changes` body":                  MaxChangesBody,
		"changed files":                                    MaxChangedFiles,
		"`PUT /runs/{run}/patch` body":                     MaxPatchBody,
		"`POST /runs/{run}/report` body":                   report.MaxBytes,
		"`POST /runs/{run}/copy` body":                     MaxCopyBody,
		"`POST /deliveries/{delivery}/step` body":          MaxStepBody,
		"`POST /deliveries/{delivery}/source-delete` body": MaxSourceDeleteBody,
		"`POST /deliveries/{delivery}/pr` body":            MaxPRBody,
		"`POST /merges` body":                              MaxMergeBody,
		"files per conflict set":                           MaxMergeFiles,
		"`PUT /merges/{set}/files/{n}/{side}` body":        MaxMergeFile,
		"`GET /merges/{set}/files/{n}/result` answer":      MaxMergeResult,
	}, documented, "docs/protocol.md limits differ from the client's")
}

func readProtocol(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../docs/protocol.md")
	require.NoError(t, err)
	return string(data)
}
