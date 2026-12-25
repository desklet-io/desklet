package hostapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

const (
	ActionMerge     = "merge"
	ActionMergePush = "merge_push"
	ActionPR        = "pr"

	StepCommit = "commit"
	StepMerge  = "merge"
	StepPush   = "push"
	StepPR     = "pr"

	StepDone     = "done"
	StepFailed   = "failed"
	StepConflict = "conflict"

	EndLeft     = "left"
	EndCanceled = "canceled"

	SourceDeleted      = "deleted"
	SourceDeleteFailed = "failed"

	SideBase   = "base"
	SideTarget = "target"
	SideSource = "source"
)

type DeliverCommand struct {
	Delivery   string      `json:"delivery"`
	Run        string      `json:"run"`
	Task       string      `json:"task"`
	Folder     string      `json:"folder"`
	Action     string      `json:"action"`
	Commit     bool        `json:"commit"`
	NewBranch  bool        `json:"new_branch"`
	Source     string      `json:"source"`
	SourceSHA  string      `json:"source_sha"`
	Target     string      `json:"target"`
	Message    string      `json:"message"`
	PR         *DeliverPR  `json:"pr"`
	Done       StepsDone   `json:"done"`
	Resolution *Resolution `json:"resolution"`
	End        string      `json:"end"`
}

type DeliverPR struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Base  string `json:"base"`
}

// a step Desklet already holds a result for has its field set
type StepsDone struct {
	Commit *string `json:"commit"`
	Merge  *string `json:"merge"`
	Push   *bool   `json:"push"`
	PR     *string `json:"pr"`
}

type Resolution struct {
	Set string `json:"set,omitempty"`
	Run string `json:"run,omitempty"`
}

type DeleteBranchCommand struct {
	Delivery string `json:"delivery"`
	Attempt  int    `json:"attempt"`
	Folder   string `json:"folder"`
	Branch   string `json:"branch"`
	Sha      string `json:"sha"`
	Target   string `json:"target"`
}

type StepReq struct {
	Step        string   `json:"step"`
	State       string   `json:"state"`
	CommitSHA   string   `json:"commit_sha,omitempty"`
	MergeSHA    string   `json:"merge_sha,omitempty"`
	FastForward *bool    `json:"fast_forward,omitempty"`
	PRURL       string   `json:"pr_url,omitempty"`
	PRNumber    int      `json:"pr_number,omitempty"`
	Set         string   `json:"set,omitempty"`
	Error       string   `json:"error,omitempty"`
	Files       []string `json:"files,omitempty"`
}

type PRReport struct {
	State    string      `json:"state"`
	Checks   PRChecks    `json:"checks"`
	Review   string      `json:"review"`
	Reviewer string      `json:"reviewer,omitempty"`
	Conflict bool        `json:"conflict"`
	Comments []PRComment `json:"comments"`
	Log      string      `json:"log,omitempty"`
}

type PRChecks struct {
	State  string   `json:"state"`
	Failed []string `json:"failed"`
}

type PRComment struct {
	Author string `json:"author"`
	Body   string `json:"body"`
}

type SourceDeleteReq struct {
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
}

type MergeSetReq struct {
	Owner     string      `json:"owner"`
	TargetSHA string      `json:"target_sha"`
	SourceSHA string      `json:"source_sha"`
	Files     []MergeFile `json:"files"`
}

type MergeFile struct {
	N     int        `json:"n"`
	Path  string     `json:"path"`
	Kind  string     `json:"kind"`
	Mode  string     `json:"mode,omitempty"`
	EOL   string     `json:"eol,omitempty"`
	BOM   bool       `json:"bom"`
	Sizes MergeSizes `json:"sizes"`
}

// a nil size is a side that has no such file
type MergeSizes struct {
	Base   *int64 `json:"base"`
	Target *int64 `json:"target"`
	Source *int64 `json:"source"`
}

type MergeTake struct {
	N    int    `json:"n"`
	Take string `json:"take"`
}

func (c *Client) DeliveryStep(ctx context.Context, delivery string, req StepReq) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	err := c.call(ctx, http.MethodPost, deliveryPath(delivery, "step"), nil, req, &out, callTimeout)
	if err != nil {
		return "", fmt.Errorf("post delivery step: %w", deliveryError(err))
	}
	return out.State, nil
}

func (c *Client) SourceDeleted(ctx context.Context, delivery string, req SourceDeleteReq) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	err := c.call(ctx, http.MethodPost, deliveryPath(delivery, "source-delete"), nil, req, &out, callTimeout)
	if err != nil {
		return "", fmt.Errorf("post source delete: %w", deliveryError(err))
	}
	return out.State, nil
}

func (c *Client) PullRequest(ctx context.Context, delivery string, req PRReport) error {
	if err := c.call(ctx, http.MethodPost, deliveryPath(delivery, "pr"), nil, req, nil, callTimeout); err != nil {
		return fmt.Errorf("post pull request: %w", deliveryError(err))
	}
	return nil
}

func (c *Client) CreateMergeSet(ctx context.Context, req MergeSetReq) (string, error) {
	var out struct {
		Set string `json:"set"`
	}
	if err := c.call(ctx, http.MethodPost, "/merges", nil, req, &out, callTimeout); err != nil {
		return "", fmt.Errorf("create merge set: %w", deliveryError(err))
	}
	return out.Set, nil
}

func (c *Client) PutMergeFile(ctx context.Context, set string, n int, side string, data []byte) error {
	r := request{method: http.MethodPut, path: mergeFilePath(set, n, side), body: data,
		contentType: "application/octet-stream", timeout: callTimeout}
	if err := c.send(ctx, r); err != nil {
		return fmt.Errorf("put merge file: %w", deliveryError(err))
	}
	return nil
}

func (c *Client) CompleteMergeSet(ctx context.Context, set string) error {
	if err := c.call(ctx, http.MethodPost, mergePath(set, "complete"), nil, nil, nil, callTimeout); err != nil {
		return fmt.Errorf("complete merge set: %w", deliveryError(err))
	}
	return nil
}

func (c *Client) MergeResolution(ctx context.Context, set string) ([]MergeTake, error) {
	var out struct {
		Files []MergeTake `json:"files"`
	}
	if err := c.call(ctx, http.MethodGet, mergePath(set, "resolution"), nil, nil, &out, callTimeout); err != nil {
		return nil, fmt.Errorf("get merge resolution: %w", deliveryError(err))
	}
	return out.Files, nil
}

func (c *Client) MergeResult(ctx context.Context, set string, n int) ([]byte, error) {
	var out []byte
	r := request{method: http.MethodGet, path: mergeFilePath(set, n, "result"), raw: &out, maxRaw: MaxMergeResult,
		timeout: callTimeout}
	if err := c.send(ctx, r); err != nil {
		return nil, fmt.Errorf("get merge result: %w", deliveryError(err))
	}
	return out, nil
}

func deliveryError(err error) error {
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict {
		return fmt.Errorf("%w: %w", ErrNotWaiting, err)
	}
	return rejectedError(err)
}

func deliveryPath(delivery, tail string) string {
	return "/deliveries/" + url.PathEscape(delivery) + "/" + tail
}

func mergePath(set, tail string) string {
	return "/merges/" + url.PathEscape(set) + "/" + tail
}

func mergeFilePath(set string, n int, side string) string {
	return mergePath(set, "files/"+strconv.Itoa(n)+"/"+url.PathEscape(side))
}
