package fakedesklet

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	APIPrefix = "/api/agent/v1"
	ClientID  = "desklet-cli"

	InboxID    = "dsk_1"
	WorkDeskID = "dsk_2"

	ModeAppend = "append"
	ModeRead   = "read"

	connectionName = "Desklet CLI"
	accessTTL      = time.Hour
	deviceTTL      = 10 * time.Minute
	defaultLimit   = 50
	maxLimit       = 200
	searchLimit    = 20
	maxSearchLimit = 50
	maxStatusText  = 200
	maxJSONBody    = 4 << 20
	shareTTL       = 24 * time.Hour
	shareMaxLoads  = 50

	DefaultMultipartThreshold = 100 << 20
	DefaultPartSize           = 16 << 20
)

const (
	codeDecode           = 1
	codeNotFound         = 3
	codeValidation       = 4
	codeInvalidToken     = 9
	codeConflict         = 10
	codeUploadIncomplete = 14
	codeReadMode         = 16
	codeTaskState        = 25
	codeAgentBusy        = 26
	codeUpdateRequired   = 30
	codeReplaced         = 39
)

type connHandler func(http.ResponseWriter, *http.Request, *connection)

type Opts struct {
	Mode               string
	ApproveAfterPolls  int
	MultipartThreshold int64
	PartSize           int64
	MaxFileSize        int64
	MCP                http.Handler
	HostMinVersion     string
}

type Author struct {
	Type string  `json:"type"`
	ID   *string `json:"id"`
	Name string  `json:"name"`
}

type File struct {
	Size   int64  `json:"size"`
	MIME   string `json:"mime"`
	Width  *int   `json:"width"`
	Height *int   `json:"height"`
	Thumb  bool   `json:"thumb"`
}

type Desk struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Position  int       `json:"position"`
	Inbox     bool      `json:"inbox"`
	OpenCount *int      `json:"openCount"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Status struct {
	State  string    `json:"state"`
	Text   string    `json:"text"`
	ItemID *string   `json:"itemId"`
	TaskID *string   `json:"taskId"`
	At     time.Time `json:"at"`
}

type Request struct {
	Method string
	Path   string
	Query  string
	Auth   bool
	S3     bool
	Run    string
}

type Revocation struct {
	Token string
	Hint  string
}

type fault struct {
	method, path string
	status       int
	body         string
	headers      map[string]string
}

type connection struct {
	id      string
	mode    string
	access  string
	refresh string
	revoked bool
	host    *host
}

type Server struct {
	api, s3 *httptest.Server
	opts    Opts

	mu            sync.Mutex
	seq           int
	desks         []Desk
	items         []Item
	tasks         []Task
	taskMessages  []TaskMessage
	conns         []*connection
	devices       map[string]*deviceRequest
	deviceCodes   []string
	denied        bool
	refreshGrants int
	reconnects    []string
	revocations   []Revocation
	faults        []fault
	requests      []Request
	signatures    map[string]string
	uploads       map[string]*upload
	shares        []*share
	hosts         []*host
	runs          map[string]*run
	deliveries    map[string]*hostDelivery
	merges        map[string]*MergeSetView
	returned      map[string]StartComment
	rejectReport  bool
	wake          chan struct{}
	status        Status
	hostMin       string
	hostAgent     string
	hostCalls     int
}

func New(t testing.TB, opts Opts) *Server {
	t.Helper()
	if opts.Mode == "" {
		opts.Mode = ModeAppend
	}
	if opts.MultipartThreshold == 0 {
		opts.MultipartThreshold = DefaultMultipartThreshold
	}
	if opts.PartSize == 0 {
		opts.PartSize = DefaultPartSize
	}
	s := &Server{
		opts: opts, devices: map[string]*deviceRequest{}, signatures: map[string]string{}, uploads: map[string]*upload{},
		runs: map[string]*run{}, deliveries: map[string]*hostDelivery{}, merges: map[string]*MergeSetView{},
		returned: map[string]StartComment{}, wake: make(chan struct{}),
		hostMin: opts.HostMinVersion,
	}
	now := time.Now().UTC().Truncate(time.Second)
	s.desks = []Desk{
		{ID: InboxID, Name: "Inbox", Position: 0, Inbox: true, CreatedAt: now, UpdatedAt: now},
		{ID: WorkDeskID, Name: "Work", Position: 1, CreatedAt: now, UpdatedAt: now},
	}
	s.seq = len(s.desks)

	s.api = httptest.NewServer(s.wrap(false, s.apiRoutes()))
	s.s3 = httptest.NewServer(s.wrap(true, s.s3Routes()))
	t.Cleanup(func() {
		s.api.Close()
		s.s3.Close()
	})
	return s
}

func (s *Server) URL() string   { return s.api.URL }
func (s *Server) S3URL() string { return s.s3.URL }

func (s *Server) Down() { s.api.Close() }

func (s *Server) LastStatus() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) FailNext(method, path string, status int, body string, headers map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append(s.faults, fault{method: method, path: path, status: status, body: body, headers: headers})
}

func (s *Server) wrap(isS3 bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, Request{
			Method: r.Method, Path: r.URL.Path, Query: redactQuery(r.URL.Query()),
			Auth: r.Header.Get("Authorization") != "", S3: isS3, Run: r.Header.Get(RunHeader),
		})
		f, ok := s.takeFault(r.Method, r.URL.Path)
		s.mu.Unlock()
		if ok {
			for k, v := range f.headers {
				w.Header().Set(k, v)
			}
			if f.body != "" && w.Header().Get("Content-Type") == "" {
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte(f.body))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) takeFault(method, path string) (fault, bool) {
	for i, f := range s.faults {
		if f.method == method && f.path == path {
			s.faults = slices.Delete(s.faults, i, i+1)
			return f, true
		}
	}
	return fault{}, false
}

func (s *Server) apiRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/device_authorization", s.deviceAuthorization)
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.HandleFunc("POST /oauth/revoke", s.revoke)
	mux.HandleFunc("POST /api/share/open", s.openShare)
	mux.HandleFunc("POST /api/share/download", s.shareDownload)
	mux.HandleFunc("GET "+APIPrefix+"/desks", s.agent(s.listDesks))
	mux.HandleFunc("GET "+APIPrefix+"/desks/{id}/items", s.agent(s.listItems))
	mux.HandleFunc("GET "+APIPrefix+"/items/{id}", s.agent(s.getItem))
	mux.HandleFunc("GET "+APIPrefix+"/items/{id}/download", s.agent(s.download))
	mux.HandleFunc("GET "+APIPrefix+"/search", s.agent(s.search))
	mux.HandleFunc("POST "+APIPrefix+"/status", s.agent(s.setStatus))
	mux.HandleFunc("POST "+APIPrefix+"/items", s.agent(s.writer(s.createItem)))
	mux.HandleFunc("POST "+APIPrefix+"/uploads", s.agent(s.writer(s.createUpload)))
	mux.HandleFunc("POST "+APIPrefix+"/uploads/{id}/complete", s.agent(s.writer(s.completeUpload)))
	s.taskRoutes(mux)
	s.hostRoutes(mux)
	if s.opts.MCP != nil {
		for _, method := range []string{"POST", "GET", "DELETE"} {
			mux.Handle(method+" /mcp", s.gateway(s.opts.MCP))
		}
	}
	return mux
}

func (s *Server) s3Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /bucket/blobs/{id}", s.serveBlob)
	mux.HandleFunc("PUT /bucket/uploads/{id}", s.putObject)
	mux.HandleFunc("PUT /bucket/uploads/{id}/parts/{n}", s.putObject)
	return mux
}

func (s *Server) agent(h connHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		metadata := fmt.Sprintf("resource_metadata=%q", s.api.URL+"/.well-known/oauth-protected-resource")
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			w.Header().Set("WWW-Authenticate", "Bearer "+metadata)
			apiError(w, http.StatusUnauthorized, codeInvalidToken, "invalid token")
			return
		}
		s.mu.Lock()
		c := s.connByAccess(tok)
		s.mu.Unlock()
		if c == nil || c.host != nil {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", `+metadata)
			apiError(w, http.StatusUnauthorized, codeInvalidToken, "invalid token")
			return
		}
		h(w, r, c)
	}
}

func (s *Server) writer(h connHandler) connHandler {
	return func(w http.ResponseWriter, r *http.Request, c *connection) {
		if c.mode != ModeAppend {
			apiError(w, http.StatusForbidden, codeReadMode, "this connection can only read")
			return
		}
		h(w, r, c)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, codeDecode, "invalid json")
		return false
	}
	return true
}

func (s *Server) nextID(prefix string) string {
	s.seq++
	return prefix + "_" + strconv.Itoa(s.seq)
}

func apiError(w http.ResponseWriter, status, code int, message string) {
	writeJSON(w, status, struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	}{message, code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func redactQuery(q url.Values) string {
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || strings.Contains(lk, "token") || lk == "code" || lk == "signature" {
			q[k] = []string{"REDACTED"}
		}
	}
	return q.Encode()
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func ptr[T any](v T) *T { return &v }
