package acp

import (
	"context"
	"fmt"
)

func (c *Conn) Initialize(ctx context.Context, client Implementation) (InitializeResult, error) {
	var res InitializeResult
	params := InitializeParams{ProtocolVersion: ProtocolVersion, ClientInfo: client}
	if err := c.Call(ctx, "initialize", params, &res); err != nil {
		return InitializeResult{}, fmt.Errorf("initialize: %w", err)
	}
	return res, nil
}

func (c *Conn) NewSession(ctx context.Context, cwd string, servers []MCPServer) (Session, error) {
	var res Session
	params := NewSessionParams{Cwd: cwd, MCPServers: withHeaders(servers)}
	if err := c.Call(ctx, "session/new", params, &res); err != nil {
		return Session{}, fmt.Errorf("new session: %w", err)
	}
	return res, nil
}

func (c *Conn) LoadSession(ctx context.Context, sessionID, cwd string, servers []MCPServer) (Session, error) {
	return c.reopen(ctx, "session/load", sessionID, cwd, servers)
}

func (c *Conn) ResumeSession(ctx context.Context, sessionID, cwd string, servers []MCPServer) (Session, error) {
	return c.reopen(ctx, "session/resume", sessionID, cwd, servers)
}

func (c *Conn) reopen(ctx context.Context, method, sessionID, cwd string, servers []MCPServer) (Session, error) {
	var res Session
	params := SessionParams{SessionID: sessionID, Cwd: cwd, MCPServers: withHeaders(servers)}
	if err := c.Call(ctx, method, params, &res); err != nil {
		return Session{}, fmt.Errorf("%s: %w", method, err)
	}
	res.SessionID = sessionID
	return res, nil
}

func (c *Conn) CloseSession(ctx context.Context, sessionID string) error {
	if err := c.Call(ctx, "session/close", sessionRef{SessionID: sessionID}, nil); err != nil {
		return fmt.Errorf("close session: %w", err)
	}
	return nil
}

func (c *Conn) Prompt(ctx context.Context, sessionID, text string) (StopReason, error) {
	params := struct {
		SessionID string         `json:"sessionId"`
		Prompt    []ContentBlock `json:"prompt"`
	}{sessionID, []ContentBlock{{Type: "text", Text: text}}}

	var res PromptResult
	if err := c.Call(ctx, "session/prompt", params, &res); err != nil {
		return "", fmt.Errorf("prompt: %w", err)
	}
	return res.StopReason, nil
}

func (c *Conn) Cancel(sessionID string) error {
	return c.Notify("session/cancel", sessionRef{SessionID: sessionID})
}

func (c *Conn) SetConfigOption(ctx context.Context, sessionID, configID, value string) ([]ConfigOption, error) {
	params := struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
	}{sessionID, configID, value}

	var res struct {
		ConfigOptions []ConfigOption `json:"configOptions"`
	}
	if err := c.Call(ctx, "session/set_config_option", params, &res); err != nil {
		return nil, fmt.Errorf("set config option %s: %w", configID, err)
	}
	return res.ConfigOptions, nil
}

func (c *Conn) SetMode(ctx context.Context, sessionID, modeID string) error {
	params := struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
	}{sessionID, modeID}

	if err := c.Call(ctx, "session/set_mode", params, nil); err != nil {
		return fmt.Errorf("set mode %s: %w", modeID, err)
	}
	return nil
}

type sessionRef struct {
	SessionID string `json:"sessionId"`
}

func withHeaders(servers []MCPServer) []MCPServer {
	out := make([]MCPServer, len(servers))
	for i, s := range servers {
		if s.Headers == nil {
			s.Headers = []HTTPHeader{}
		}
		out[i] = s
	}
	return out
}
