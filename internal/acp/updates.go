package acp

import (
	"encoding/json"
	"fmt"
)

type Update interface {
	variant()
}

type MessageChunk struct {
	MessageID string       `json:"messageId,omitempty"`
	Content   ContentBlock `json:"content"`
}

type ToolCall struct {
	ID        string          `json:"toolCallId"`
	Title     string          `json:"title,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Status    string          `json:"status,omitempty"`
	Content   []ToolContent   `json:"content,omitempty"`
	Locations []Location      `json:"locations,omitempty"`
	RawInput  json.RawMessage `json:"rawInput,omitempty"`
}

type ToolCallUpdate ToolCall

type ToolContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	OldText *string       `json:"oldText,omitempty"`
	NewText string        `json:"newText,omitempty"`
}

type Location struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

type Plan struct {
	Entries []PlanEntry `json:"entries"`
}

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}

type Usage struct {
	Used int64 `json:"used"`
	Size int64 `json:"size"`
	Cost *Cost `json:"cost,omitempty"`
}

type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

func (MessageChunk) variant()   {}
func (ToolCall) variant()       {}
func (ToolCallUpdate) variant() {}
func (Plan) variant()           {}
func (Usage) variant()          {}

func decodeUpdate(raw json.RawMessage) (Update, string, error) {
	var head struct {
		Variant string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, "", fmt.Errorf("decode update: %w", err)
	}

	var u Update
	var err error
	switch head.Variant {
	case "agent_message_chunk":
		u, err = decodeAs[MessageChunk](raw)
	case "tool_call":
		u, err = decodeAs[ToolCall](raw)
	case "tool_call_update":
		u, err = decodeAs[ToolCallUpdate](raw)
	case "plan":
		u, err = decodeAs[Plan](raw)
	case "usage_update":
		u, err = decodeAs[Usage](raw)
	default:
		return nil, head.Variant, nil
	}
	if err != nil {
		return nil, head.Variant, fmt.Errorf("decode %s: %w", head.Variant, err)
	}
	return u, head.Variant, nil
}

func decodeAs[T Update](raw json.RawMessage) (Update, error) {
	var v T
	err := json.Unmarshal(raw, &v)
	return v, err
}
