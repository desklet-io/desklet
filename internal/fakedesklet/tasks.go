package fakedesklet

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxTaskWait    = 45
	taskOfferLimit = 5
	taskPageSize   = 50
)

type TaskRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Party struct {
	Type string `json:"type"`
	Role string `json:"role,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type TaskItem struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type TaskAttachment struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	ContentType *string `json:"contentType"`
	Size        *int64  `json:"size"`
}

// Task is the Agent API view; the json:"-" fields seed the detail and record what agents did.
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Desk      TaskRef   `json:"desk"`
	Queue     *TaskRef  `json:"queue"`
	From      Party     `json:"from"`
	CreatedAt time.Time `json:"createdAt"`
	StateAt   time.Time `json:"stateAt"`

	Instruction      string    `json:"-"`
	QueueInstruction string    `json:"-"`
	References       []string  `json:"-"`
	Inputs           []string  `json:"-"`
	Review           bool      `json:"-"`
	Runs             []TaskRun `json:"-"`
	Outputs          []string  `json:"-"`
}

type TaskRun struct {
	ID        string     `json:"id"`
	Agent     TaskRef    `json:"agent"`
	Attempt   int        `json:"attempt"`
	State     string     `json:"state"`
	Outputs   []TaskItem `json:"outputs"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
}

type TaskMessage struct {
	ID          string           `json:"id"`
	TaskID      string           `json:"taskId"`
	From        Party            `json:"from"`
	Kind        string           `json:"kind"`
	Text        string           `json:"text"`
	ReplyTo     *string          `json:"replyTo"`
	Attachments []TaskAttachment `json:"attachments"`
	CreatedAt   time.Time        `json:"createdAt"`

	delivered bool
}

type taskQueue struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Instruction string     `json:"instruction"`
	References  []TaskItem `json:"references"`
}

type taskInput struct {
	TaskItem
	Changed bool `json:"changed"`
}

type taskDetail struct {
	Task
	Instruction string      `json:"instruction"`
	Queue       *taskQueue  `json:"queue"`
	Inputs      []taskInput `json:"inputs"`
	Runs        []TaskRun   `json:"runs"`
	Decisions   []struct{}  `json:"decisions"`
	Parent      any         `json:"parent"`
	Children    []struct{}  `json:"children"`
}

type taskPostReq struct {
	Kind        string   `json:"kind"`
	Text        string   `json:"text"`
	ReplyTo     string   `json:"replyTo"`
	Attachments []string `json:"attachments"`
}

var ownerParty = Party{Type: "human", Role: "owner", ID: "psn_1", Name: "Owner"}

// AddTask fills empty fields: the Inbox desk, the queued state and the owner as the author.
func (s *Server) AddTask(t Task) Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.ID = s.nextID("tsk")
	if t.Desk.ID == "" {
		t.Desk.ID = InboxID
	}
	if i := slices.IndexFunc(s.desks, func(d Desk) bool { return d.ID == t.Desk.ID }); i >= 0 && t.Desk.Name == "" {
		t.Desk.Name = s.desks[i].Name
	}
	if t.State == "" {
		t.State = "queued"
	}
	if t.From.Type == "" {
		t.From = ownerParty
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC().Truncate(time.Second)
	}
	if t.StateAt.IsZero() {
		t.StateAt = t.CreatedAt
	}
	s.tasks = append(s.tasks, t)
	s.notify()
	return t
}

func (s *Server) Task(id string) (Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(id)
	if t == nil {
		return Task{}, false
	}
	return *t, true
}

// AddTaskMessage posts a message from a person (the owner when from is empty) and resumes a waiting task.
func (s *Server) AddTaskMessage(taskID string, from Party, kind, text string, attachments ...string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(taskID)
	if t == nil {
		panic("fakedesklet: no task " + taskID)
	}
	if from.Type == "" {
		from = ownerParty
	}
	m := TaskMessage{
		ID: s.nextID("tmg"), TaskID: taskID, From: from, Kind: kind, Text: text, Attachments: []TaskAttachment{},
		CreatedAt: time.Now().UTC(),
	}
	for _, id := range attachments {
		it := s.items[s.itemIndex(id)]
		m.Attachments = append(m.Attachments, TaskAttachment{ID: it.ID, Kind: it.Kind, Title: it.Title})
	}
	s.taskMessages = append(s.taskMessages, m)
	if t.State == "waiting" {
		s.setTaskState(t, "running")
	}
	s.notify()
	return m.ID
}

func (s *Server) taskRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+APIPrefix+"/tasks", s.agent(s.listTasks))
	mux.HandleFunc("GET "+APIPrefix+"/tasks/wait", s.agent(s.waitTasks))
	mux.HandleFunc("GET "+APIPrefix+"/tasks/{id}", s.agent(s.getTask))
	mux.HandleFunc("POST "+APIPrefix+"/tasks/{id}/take", s.agent(s.takeTask))
	mux.HandleFunc("POST "+APIPrefix+"/tasks/{id}/messages", s.agent(s.postTaskMessage))
	mux.HandleFunc("POST "+APIPrefix+"/tasks/{id}/complete", s.agent(s.completeTask))
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request, _ *connection) {
	q := r.URL.Query()
	var states []string
	switch q.Get("state") {
	case "", "open":
		states = []string{"queued", "running", "waiting", "review", "failed"}
	case "closed":
		states = []string{"done", "rejected", "canceled"}
	case "all":
		states = nil
	default:
		apiError(w, http.StatusBadRequest, codeValidation, "state: must be open, closed or all")
		return
	}
	limit := defaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			apiError(w, http.StatusBadRequest, codeValidation, "limit: not a number")
			return
		}
		if n > 0 {
			limit = min(n, maxLimit)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	queue := q.Get("queue")
	out := []Task{}
	for i := len(s.tasks) - 1; i >= 0 && len(out) < limit; i-- {
		t := s.tasks[i]
		if (states == nil || slices.Contains(states, t.State)) && (queue == "" || t.Queue != nil && t.Queue.ID == queue) {
			out = append(out, t)
		}
	}
	writeJSON(w, http.StatusOK, struct {
		Tasks []Task `json:"tasks"`
	}{out})
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request, _ *connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(r.PathValue("id"))
	if t == nil {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}

	d := taskDetail{
		Task: *t, Instruction: t.Instruction, Inputs: []taskInput{}, Runs: slices.Clone(t.Runs),
		Decisions: []struct{}{}, Children: []struct{}{},
	}
	if d.Runs == nil {
		d.Runs = []TaskRun{}
	}
	for _, id := range t.Inputs {
		d.Inputs = append(d.Inputs, taskInput{TaskItem: s.taskItem(id)})
	}
	if t.Queue != nil {
		d.Queue = &taskQueue{ID: t.Queue.ID, Name: t.Queue.Name, Instruction: t.QueueInstruction, References: []TaskItem{}}
		for _, id := range t.References {
			d.Queue.References = append(d.Queue.References, s.taskItem(id))
		}
	}

	msgs := []TaskMessage{}
	for _, m := range s.taskMessages {
		if m.TaskID == t.ID {
			msgs = append(msgs, m)
		}
	}
	if before := r.URL.Query().Get("before"); before != "" {
		i := slices.IndexFunc(msgs, func(m TaskMessage) bool { return m.ID == before })
		if i < 0 {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
		msgs = msgs[:i]
	}
	hasMore := len(msgs) > taskPageSize
	if hasMore {
		msgs = msgs[len(msgs)-taskPageSize:]
	}
	writeJSON(w, http.StatusOK, struct {
		Task     taskDetail    `json:"task"`
		Messages []TaskMessage `json:"messages"`
		HasMore  bool          `json:"hasMore"`
	}{d, msgs, hasMore})
}

func (s *Server) takeTask(w http.ResponseWriter, r *http.Request, c *connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(r.PathValue("id"))
	if t == nil {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	if run := activeRun(t); run != nil && run.Agent.ID == c.id {
		writeTake(w, *t, *run)
		return
	}
	if t.State != "queued" {
		apiError(w, http.StatusConflict, codeTaskState, "the task is not in a state that allows this")
		return
	}
	if s.connTask(c) != nil {
		apiError(w, http.StatusConflict, codeAgentBusy, "the agent already runs a task")
		return
	}

	run := TaskRun{
		ID: s.nextID("run"), Agent: TaskRef{ID: c.id, Name: connectionName}, Attempt: len(t.Runs) + 1,
		State: "active", Outputs: []TaskItem{}, StartedAt: time.Now().UTC(),
	}
	t.Runs = append(t.Runs, run)
	s.setTaskState(t, "running")
	writeTake(w, *t, run)
}

func writeTake(w http.ResponseWriter, t Task, run TaskRun) {
	writeJSON(w, http.StatusOK, struct {
		Task    Task   `json:"task"`
		RunID   string `json:"runId"`
		Attempt int    `json:"attempt"`
	}{t, run.ID, run.Attempt})
}

func (s *Server) postTaskMessage(w http.ResponseWriter, r *http.Request, c *connection) {
	var req taskPostReq
	if !decodeBody(w, r, &req) {
		return
	}
	switch {
	case req.Kind != "message" && req.Kind != "question" && req.Kind != "answer":
		apiError(w, http.StatusBadRequest, codeValidation, "kind: must be message, question or answer")
		return
	case strings.TrimSpace(req.Text) == "":
		apiError(w, http.StatusBadRequest, codeValidation, "text: required")
		return
	case req.Kind == "answer" && len(req.Attachments) > 0:
		apiError(w, http.StatusBadRequest, codeValidation, "attachments: an answer takes no attachments")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(r.PathValue("id"))
	if t == nil {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	run := activeRun(t)
	if run == nil || run.Agent.ID != c.id {
		apiError(w, http.StatusConflict, codeTaskState, "the task is not in a state that allows this")
		return
	}
	m := TaskMessage{
		ID: s.nextID("tmg"), TaskID: t.ID, From: Party{Type: "agent", Role: "agent", ID: c.id, Name: connectionName},
		Kind: req.Kind, Text: strings.TrimSpace(req.Text), Attachments: []TaskAttachment{}, CreatedAt: time.Now().UTC(),
	}
	for _, id := range req.Attachments {
		i := s.itemIndex(id)
		if i < 0 {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
		it := s.items[i]
		a := TaskAttachment{ID: it.ID, Kind: it.Kind, Title: it.Title}
		if it.File != nil {
			a.ContentType, a.Size = ptr(it.File.MIME), ptr(it.File.Size)
		}
		m.Attachments = append(m.Attachments, a)
	}
	if req.ReplyTo != "" {
		if !slices.ContainsFunc(s.taskMessages, func(o TaskMessage) bool { return o.ID == req.ReplyTo && o.TaskID == t.ID }) {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
		m.ReplyTo = ptr(req.ReplyTo)
	}

	s.taskMessages = append(s.taskMessages, m)
	switch req.Kind {
	case "question":
		s.setTaskState(t, "waiting")
	case "answer":
		s.finishTask(t, run, nil)
	}
	writeJSON(w, http.StatusCreated, struct {
		Message TaskMessage `json:"message"`
		State   string      `json:"state"`
	}{m, t.State})
}

func (s *Server) completeTask(w http.ResponseWriter, r *http.Request, c *connection) {
	var req struct {
		Outputs []string `json:"outputs"`
	}
	if r.ContentLength != 0 && !decodeBody(w, r, &req) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.task(r.PathValue("id"))
	if t == nil {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	for _, id := range req.Outputs {
		if s.itemIndex(id) < 0 {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
	}
	run := activeRun(t)
	if run == nil || run.Agent.ID != c.id {
		if !repeatComplete(t, c, req.Outputs) {
			apiError(w, http.StatusConflict, codeTaskState, "the task is not in a state that allows this")
			return
		}
	} else {
		s.finishTask(t, run, req.Outputs)
	}
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{t.State})
}

func repeatComplete(t *Task, c *connection, outputs []string) bool {
	if len(t.Runs) == 0 {
		return false
	}
	last := t.Runs[len(t.Runs)-1]
	return last.Agent.ID == c.id && last.State == "finished" && len(outputs) == len(t.Outputs) &&
		!slices.ContainsFunc(outputs, func(id string) bool { return !slices.Contains(t.Outputs, id) })
}

func (s *Server) waitTasks(w http.ResponseWriter, r *http.Request, c *connection) {
	wait := 0
	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			apiError(w, http.StatusBadRequest, codeValidation, "wait must be a number of seconds from 0 to 45")
			return
		}
		wait = min(n, maxTaskWait)
	}

	deadline := time.NewTimer(time.Duration(wait) * time.Second)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		wake := s.wake
		tasks, current := []Task{}, (*Task)(nil)
		if t := s.connTask(c); t != nil {
			current = ptr(*t)
		} else {
			tasks = s.offers()
		}
		msgs := s.deliverMessages(c)
		s.mu.Unlock()

		if len(tasks) > 0 || len(msgs) > 0 || wait == 0 {
			writeJSON(w, http.StatusOK, struct {
				Tasks    []Task        `json:"tasks"`
				Messages []TaskMessage `json:"messages"`
				Current  *Task         `json:"current"`
			}{tasks, msgs, current})
			return
		}

		select {
		case <-wake:
		case <-deadline.C:
			wait = 0
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) offers() []Task {
	out := []Task{}
	for _, t := range s.tasks {
		if t.State == "queued" && len(out) < taskOfferLimit {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) deliverMessages(c *connection) []TaskMessage {
	out := []TaskMessage{}
	for i := range s.taskMessages {
		m := &s.taskMessages[i]
		t := s.task(m.TaskID)
		if m.delivered || m.From.Type == "agent" || len(t.Runs) == 0 || t.Runs[len(t.Runs)-1].Agent.ID != c.id {
			continue
		}
		m.delivered = true
		out = append(out, *m)
	}
	return out
}

func (s *Server) finishTask(t *Task, run *TaskRun, outputs []string) {
	now := time.Now().UTC()
	run.State, run.EndedAt = "finished", &now
	for _, id := range outputs {
		run.Outputs = append(run.Outputs, s.taskItem(id))
	}
	t.Outputs = slices.Clone(outputs)
	if t.Review {
		s.setTaskState(t, "review")
		return
	}
	s.setTaskState(t, "done")
}

func (s *Server) setTaskState(t *Task, state string) {
	t.State, t.StateAt = state, time.Now().UTC().Truncate(time.Second)
	s.notify()
}

func (s *Server) connTask(c *connection) *Task {
	for i := range s.tasks {
		if run := activeRun(&s.tasks[i]); run != nil && run.Agent.ID == c.id {
			return &s.tasks[i]
		}
	}
	return nil
}

func activeRun(t *Task) *TaskRun {
	if len(t.Runs) == 0 || t.Runs[len(t.Runs)-1].State != "active" {
		return nil
	}
	return &t.Runs[len(t.Runs)-1]
}

func (s *Server) task(id string) *Task {
	i := slices.IndexFunc(s.tasks, func(t Task) bool { return t.ID == id })
	if i < 0 {
		return nil
	}
	return &s.tasks[i]
}

func (s *Server) taskItem(id string) TaskItem {
	if i := s.itemIndex(id); i >= 0 {
		return TaskItem{ID: id, Kind: s.items[i].Kind, Title: s.items[i].Title}
	}
	return TaskItem{ID: id}
}
