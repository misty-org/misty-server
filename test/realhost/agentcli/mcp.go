package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const protocolVersion = "2025-06-18"

// mcpClient speaks MCP over streamable HTTP with nothing but the standard library, so nothing in Misty is on both ends.
type mcpClient struct {
	url     string
	headers map[string]string
	session string
	opening sync.Mutex
	ids     atomic.Int64
}

func newMCP(path string) *mcpClient {
	raw, err := os.ReadFile(path)
	check(err)
	var config struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	check(json.Unmarshal(raw, &config))
	misty, ok := config.Servers["misty"]
	if !ok || misty.URL == "" {
		return nil
	}
	return &mcpClient{url: misty.URL, headers: misty.Headers}
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcMessage struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

func (c *mcpClient) send(ctx context.Context, method string, body []byte, session string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, value := range c.headers {
		request.Header.Set(name, value)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		request.Header.Set("Mcp-Session-Id", session)
		request.Header.Set("Mcp-Protocol-Version", protocolVersion)
	}
	return http.DefaultClient.Do(request)
}

func (c *mcpClient) request(ctx context.Context, method string, params any, session string) (json.RawMessage, string, error) {
	id := c.ids.Add(1)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, "", err
	}
	response, err := c.send(ctx, http.MethodPost, body, session)
	if err != nil {
		if ctx.Err() != nil && session != "" {
			c.cancelled(id, session)
		}
		return nil, "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 300 {
		text, _ := io.ReadAll(response.Body)
		return nil, "", fmt.Errorf("HTTP %d %s", response.StatusCode, strings.TrimSpace(string(text)))
	}
	opened := response.Header.Get("Mcp-Session-Id")
	answer, err := readAnswer(response, id)
	if err != nil && ctx.Err() != nil && session != "" {
		c.cancelled(id, session)
	}
	return answer, opened, err
}

// readAnswer finds the answer to one request, in plain JSON or among the notices of an event stream.
func readAnswer(response *http.Response, id int64) (json.RawMessage, error) {
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, err
		}
		answer, _, err := answerTo(raw, id)
		return answer, err
	}
	lines := bufio.NewReaderSize(response.Body, 1<<20)
	for {
		line, err := lines.ReadBytes('\n')
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && len(bytes.TrimSpace(data)) > 0 {
			if answer, mine, why := answerTo(data, id); mine {
				return answer, why
			}
		}
		if err != nil {
			return nil, fmt.Errorf("the stream ended without an answer: %w", err)
		}
	}
}

func answerTo(raw []byte, id int64) (json.RawMessage, bool, error) {
	var message rpcMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, true, err
	}
	if message.ID == nil || *message.ID != id || message.Method != "" {
		return nil, false, nil
	}
	if message.Error != nil {
		return nil, true, fmt.Errorf("MCP %d: %s", message.Error.Code, message.Error.Message)
	}
	return message.Result, true, nil
}

func (c *mcpClient) notify(ctx context.Context, method string, params any, session string) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	response, err := c.send(ctx, http.MethodPost, body, session)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

func (c *mcpClient) cancelled(id int64, session string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.notify(ctx, "notifications/cancelled", map[string]any{"requestId": id, "reason": "the agent stopped"}, session)
}

func (c *mcpClient) open(ctx context.Context) (string, error) {
	c.opening.Lock()
	defer c.opening.Unlock()
	if c.session != "" {
		return c.session, nil
	}
	_, session, err := c.request(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "stand-in-agent", "version": "1"},
	}, "")
	if err != nil {
		return "", err
	}
	if session == "" {
		return "", errors.New("the server gave no session")
	}
	if err := c.notify(ctx, "notifications/initialized", map[string]any{}, session); err != nil {
		return "", err
	}
	c.session = session
	return session, nil
}

func (c *mcpClient) list(ctx context.Context) (any, error) {
	session, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	raw, _, err := c.request(ctx, "tools/list", map[string]any{}, session)
	return raw, err
}

func (c *mcpClient) call(ctx context.Context, name string, args map[string]any) (any, error) {
	session, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, _, err := c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, session)
	return raw, err
}

func (c *mcpClient) close() {
	if c.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if response, err := c.send(ctx, http.MethodDelete, nil, c.session); err == nil {
		_ = response.Body.Close()
	}
}
