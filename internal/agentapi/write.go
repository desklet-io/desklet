package agentapi

import (
	"context"
	"fmt"
	"net/http"
)

type CreateItemReq struct {
	DeskID    string `json:"deskId,omitempty"`
	Kind      string `json:"kind"`
	Title     string `json:"title,omitempty"`
	Body      string `json:"body,omitempty"`
	URL       string `json:"url,omitempty"`
	VersionOf string `json:"versionOf,omitempty"`
	Summary   string `json:"summary,omitempty"`
	InReplyTo string `json:"inReplyTo,omitempty"`
}

type StatusReq struct {
	State  string `json:"state"`
	Text   string `json:"text,omitempty"`
	ItemID string `json:"itemId,omitempty"`
	TaskID string `json:"taskId,omitempty"`
}

func (c *Client) CreateItem(ctx context.Context, req CreateItemReq) (Item, error) {
	var out Item
	if err := c.do(ctx, http.MethodPost, "/items", nil, req, &out); err != nil {
		return Item{}, fmt.Errorf("create item: %w", err)
	}
	return out, nil
}

func (c *Client) SetStatus(ctx context.Context, req StatusReq) (Status, error) {
	var out struct {
		Status Status `json:"status"`
	}
	if err := c.do(ctx, http.MethodPost, "/status", nil, req, &out); err != nil {
		return Status{}, fmt.Errorf("set status: %w", err)
	}
	return out.Status, nil
}
