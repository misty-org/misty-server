package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (s *MCPOAuthService) MCPStreamableHTTP() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, ok := s.authenticateMCPBearer(w, r)
		if !ok {
			return
		}
		routeSpaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if claims.SpaceID != "" && routeSpaceID != "" && claims.SpaceID != routeSpaceID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient_scope"})
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: endpoint\ndata: " + r.URL.Path + "\n\n"))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      any             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if decodeJSONUpTo(w, r, &req, 256<<10) != nil {
			return
		}
		defaultSpaceID := routeSpaceID
		if defaultSpaceID == "" {
			defaultSpaceID = claims.SpaceID
		}
		res, rpcErr := s.dispatchMCPMethod(r.Context(), claims, defaultSpaceID, req.Method, req.Params)
		if rpcErr != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   rpcErr,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  res,
		})
	}
}

func mcpToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_channels",
			"description": "List accessible channels in a Misty Space.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"space_id": map[string]any{"type": "string"}}},
		},
		{
			"name":        "list_threads",
			"description": "List agent threads in a channel or Space.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}}},
		},
		{
			"name":        "read_thread",
			"description": "Read messages in an agent thread.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"conversation_id", "thread_id"}, "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "thread_id": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}}},
		},
		{
			"name":        "post_message",
			"description": "Leave an attributed comment in an agent thread without starting a run. Reuse request_id only to retry the same comment.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"conversation_id", "thread_id", "text"}, "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "thread_id": map[string]any{"type": "string"}, "request_id": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"}}},
		},
		{
			"name":        "list_tasks",
			"description": "List tasks in a Misty Space.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "project_id": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}}},
		},
		{
			"name":        "create_task",
			"description": "Create a task in a Misty Space project.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"project_id", "title"}, "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "project_id": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}, "status": map[string]any{"type": "string"}, "priority": map[string]any{"type": "string"}}},
		},
		{
			"name":        "read_note",
			"description": "Read a Space note by ID.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"note_id"}, "properties": map[string]any{"note_id": map[string]any{"type": "string"}}},
		},
		{
			"name":        "list_artifacts",
			"description": "List artifacts in a Misty Space.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"space_id": map[string]any{"type": "string"}, "thread_id": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}}},
		},
	}
}

func (s *MCPOAuthService) dispatchMCPMethod(ctx context.Context, claims *security.OAuthAccessClaims, defaultSpaceID, method string, params json.RawMessage) (any, map[string]any) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "misty-mcp", "version": "1.0.0"},
		}, nil
	case "notifications/initialized", "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := slices.DeleteFunc(mcpToolDefinitions(), func(tool map[string]any) bool {
			scope := "mcp:read"
			if tool["name"] == "post_message" || tool["name"] == "create_task" {
				scope = "mcp:write"
			}
			return !hasMCPScope(claims.Scope, scope)
		})
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(params, &call); err != nil {
			return nil, map[string]any{"code": -32602, "message": "invalid params"}
		}
		data, err := s.executeMCPTool(ctx, claims, defaultSpaceID, call.Name, call.Arguments)
		if err != nil {
			return map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
			}, nil
		}
		encoded, _ := json.Marshal(data)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(encoded)}},
		}, nil
	default:
		return nil, map[string]any{"code": -32601, "message": "method not found"}
	}
}

func argString(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func argInt(args map[string]any, key string) int {
	if args == nil {
		return 0
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func (s *MCPOAuthService) resolveSpaceID(claims *security.OAuthAccessClaims, defaultSpaceID string, args map[string]any) (string, error) {
	spaceID := argString(args, "space_id")
	if spaceID == "" {
		spaceID = defaultSpaceID
	}
	if (defaultSpaceID != "" && spaceID != defaultSpaceID) || (claims.SpaceID != "" && claims.SpaceID != spaceID) {
		return "", errors.New("space_id outside token scope")
	}
	if spaceID == "" {
		return "", errors.New("space_id is required")
	}
	return spaceID, nil
}

func (s *MCPOAuthService) executeMCPTool(ctx context.Context, claims *security.OAuthAccessClaims, defaultSpaceID, name string, args map[string]any) (any, error) {
	userID := claims.Subject
	switch name {
	case "list_channels":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		return s.database.SpaceConversations(ctx, userID, spaceID)
	case "list_threads":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		if convID := argString(args, "conversation_id"); convID != "" {
			return s.database.AgentThreads(ctx, userID, spaceID, convID)
		}
		limit := argInt(args, "limit")
		if limit <= 0 {
			limit = 50
		}
		return s.database.SpaceAgentThreads(ctx, userID, spaceID, "", limit)
	case "read_thread":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		return s.database.AgentThreadMessages(ctx, userID, spaceID, argString(args, "conversation_id"), argString(args, "thread_id"), 0, argInt(args, "limit"))
	case "post_message":
		if !hasMCPScope(claims.Scope, "mcp:write") {
			return nil, errors.New("missing mcp:write scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		text := argString(args, "text")
		if text == "" {
			return nil, errors.New("text is required")
		}
		message, err := s.database.PostMCPThreadComment(ctx, userID, spaceID, argString(args, "conversation_id"), argString(args, "thread_id"), claims.ClientID, argString(args, "request_id"), text)
		if err != nil {
			return nil, err
		}
		return db.AgentSent{Message: message}, nil
	case "list_tasks":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		return s.database.SpaceTasks(ctx, userID, spaceID, db.SpaceTaskQuery{
			ProjectID: argString(args, "project_id"),
			Limit:     argInt(args, "limit"),
		})
	case "create_task":
		if !hasMCPScope(claims.Scope, "mcp:write") {
			return nil, errors.New("missing mcp:write scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		projectID := argString(args, "project_id")
		title := argString(args, "title")
		if projectID == "" || title == "" {
			return nil, errors.New("project_id and title are required")
		}
		in := db.SpaceTaskInput{ProjectID: &projectID, Title: &title}
		if desc := argString(args, "description"); desc != "" {
			in.Description = &desc
		}
		if status := argString(args, "status"); status != "" {
			in.Status = &status
		}
		if prio := argString(args, "priority"); prio != "" {
			in.Priority = &prio
		}
		return s.database.CreateSpaceTask(ctx, userID, spaceID, in)
	case "read_note":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		noteID := argString(args, "note_id")
		if noteID == "" {
			return nil, errors.New("note_id is required")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		note, err := s.database.SpaceNoteByID(ctx, userID, noteID)
		if err != nil || note == nil || note.SpaceID != spaceID {
			return nil, errors.New("note unavailable in this Space")
		}
		return note, nil
	case "list_artifacts":
		if !hasMCPScope(claims.Scope, "mcp:read") {
			return nil, errors.New("missing mcp:read scope")
		}
		spaceID, err := s.resolveSpaceID(claims, defaultSpaceID, args)
		if err != nil {
			return nil, err
		}
		return s.database.Artifacts(ctx, userID, spaceID, db.ArtifactFilter{
			ThreadID: argString(args, "thread_id"),
			Limit:    argInt(args, "limit"),
		})
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}
