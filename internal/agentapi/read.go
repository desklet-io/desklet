package agentapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type ListParams struct {
	Since  *time.Time
	Kind   string
	Done   string
	Cursor string
	Limit  int
}

type SearchParams struct {
	Q     string
	Desks []string
	Kind  string
	Limit int
}

func (c *Client) Desks(ctx context.Context) (DeskList, error) {
	var out DeskList
	if err := c.do(ctx, http.MethodGet, "/desks", nil, nil, &out); err != nil {
		return DeskList{}, fmt.Errorf("list desks: %w", err)
	}
	return out, nil
}

func (c *Client) ListItems(ctx context.Context, deskID string, p ListParams) (ItemPage, error) {
	q := url.Values{}
	if p.Since != nil {
		q.Set("since", p.Since.Format(time.RFC3339))
	}
	setNonEmpty(q, "kind", p.Kind)
	setNonEmpty(q, "done", p.Done)
	setNonEmpty(q, "cursor", p.Cursor)
	setLimit(q, p.Limit)
	var out ItemPage
	if err := c.do(ctx, http.MethodGet, "/desks/"+url.PathEscape(deskID)+"/items", q, nil, &out); err != nil {
		return ItemPage{}, fmt.Errorf("list items: %w", err)
	}
	return out, nil
}

func (c *Client) GetItem(ctx context.Context, id string) (Item, error) {
	var out Item
	if err := c.do(ctx, http.MethodGet, "/items/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return Item{}, fmt.Errorf("get item: %w", err)
	}
	return out, nil
}

func (c *Client) Search(ctx context.Context, p SearchParams) ([]Item, error) {
	q := url.Values{"q": {p.Q}}
	for _, d := range p.Desks {
		q.Add("desk", d)
	}
	setNonEmpty(q, "kind", p.Kind)
	setLimit(q, p.Limit)
	var out struct {
		Items []Item `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/search", q, nil, &out); err != nil {
		return nil, fmt.Errorf("search items: %w", err)
	}
	return out.Items, nil
}

func setNonEmpty(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func setLimit(q url.Values, limit int) {
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
}
