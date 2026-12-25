package agentapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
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

type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Desk      TaskRef   `json:"desk"`
	Queue     *TaskRef  `json:"queue"`
	From      Party     `json:"from"`
	CreatedAt time.Time `json:"createdAt"`
	StateAt   time.Time `json:"stateAt"`
}

type TaskItem struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type TaskQueue struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Instruction string     `json:"instruction"`
	References  []TaskItem `json:"references"`
}

type TaskInput struct {
	TaskItem
	Changed bool `json:"changed"`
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

type TaskDecision struct {
	RunID     string    `json:"runId"`
	Verdict   string    `json:"verdict"`
	Comment   string    `json:"comment"`
	DecidedAt time.Time `json:"decidedAt"`
}

type TaskParent struct {
	ID string `json:"id"`
}

type TaskChild struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	State string   `json:"state"`
	Queue *TaskRef `json:"queue"`
}

type TaskDetail struct {
	Task
	Instruction string         `json:"instruction"`
	Queue       *TaskQueue     `json:"queue"`
	Inputs      []TaskInput    `json:"inputs"`
	Runs        []TaskRun      `json:"runs"`
	Decisions   []TaskDecision `json:"decisions"`
	Parent      *TaskParent    `json:"parent"`
	Children    []TaskChild    `json:"children"`
}

type Attachment struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	ContentType *string `json:"contentType"`
	Size        *int64  `json:"size"`
}

type ChildState struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

type TaskMessage struct {
	ID          string       `json:"id"`
	TaskID      string       `json:"taskId"`
	From        Party        `json:"from"`
	Kind        string       `json:"kind"`
	Text        string       `json:"text"`
	ReplyTo     *string      `json:"replyTo"`
	Attachments []Attachment `json:"attachments"`
	Child       *ChildState  `json:"child,omitempty"`
	CreatedAt   time.Time    `json:"createdAt"`
}

type TaskThread struct {
	Task     TaskDetail    `json:"task"`
	Messages []TaskMessage `json:"messages"`
	HasMore  bool          `json:"hasMore"`
}

type TakeResult struct {
	Task    Task   `json:"task"`
	RunID   string `json:"runId"`
	Attempt int    `json:"attempt"`
}

type PostResult struct {
	Message TaskMessage `json:"message"`
	State   string      `json:"state"`
}

type Delivery struct {
	Tasks    []Task        `json:"tasks"`
	Messages []TaskMessage `json:"messages"`
	Current  *Task         `json:"current"`
}

type TaskListParams struct {
	State string
	Queue string
	Limit int
}

type TaskPostReq struct {
	Kind        string   `json:"kind"`
	Text        string   `json:"text"`
	ReplyTo     string   `json:"replyTo,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
}

func (c *Client) Tasks(ctx context.Context, p TaskListParams) ([]Task, error) {
	q := url.Values{}
	setNonEmpty(q, "state", p.State)
	setNonEmpty(q, "queue", p.Queue)
	setLimit(q, p.Limit)
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	if err := c.do(ctx, http.MethodGet, "/tasks", q, nil, &out); err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	return out.Tasks, nil
}

func (c *Client) Task(ctx context.Context, id, before string) (TaskThread, error) {
	q := url.Values{}
	setNonEmpty(q, "before", before)
	var out TaskThread
	if err := c.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(id), q, nil, &out); err != nil {
		return TaskThread{}, fmt.Errorf("get task: %w", err)
	}
	return out, nil
}

func (c *Client) TakeTask(ctx context.Context, id string) (TakeResult, error) {
	var out TakeResult
	if err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/take", nil, nil, &out); err != nil {
		return TakeResult{}, fmt.Errorf("take task: %w", err)
	}
	return out, nil
}

func (c *Client) PostMessage(ctx context.Context, id string, req TaskPostReq) (PostResult, error) {
	var out PostResult
	if err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/messages", nil, req, &out); err != nil {
		return PostResult{}, fmt.Errorf("post task message: %w", err)
	}
	return out, nil
}

func (c *Client) CompleteTask(ctx context.Context, id string, outputs []string) (string, error) {
	in := struct {
		Outputs []string `json:"outputs"`
	}{Outputs: append([]string{}, outputs...)}
	var out struct {
		State string `json:"state"`
	}
	if err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/complete", nil, in, &out); err != nil {
		return "", fmt.Errorf("complete task: %w", err)
	}
	return out.State, nil
}

func (c *Client) WaitTasks(ctx context.Context, wait time.Duration) (Delivery, error) {
	q := url.Values{"wait": {strconv.Itoa(int(wait / time.Second))}}
	var out Delivery
	if err := c.do(ctx, http.MethodGet, "/tasks/wait", q, nil, &out); err != nil {
		return Delivery{}, fmt.Errorf("wait for tasks: %w", err)
	}
	return out, nil
}
