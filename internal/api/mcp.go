package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/alec-jensen/sofar/internal/assistant"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/tokens"
)

type ctxKey string

const principalKey ctxKey = "principal"

func principalOf(r *http.Request) *tokens.Principal {
	p, _ := r.Context().Value(principalKey).(*tokens.Principal)
	return p
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func rpcResult(w http.ResponseWriter, id json.RawMessage, result any) {
	httpx.Respond(w, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result})
}

func rpcError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	httpx.Respond(w, map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": map[string]any{"code": code, "message": msg}})
}

// hasWrite says whether a token may change things through MCP: a write scope for everything or for mcp.
func hasWrite(scopes []string) bool {
	for _, sc := range scopes {
		if sc == "write" || sc == "write:mcp" {
			return true
		}
	}
	return false
}

// mcp is the Model Context Protocol endpoint (JSON-RPC 2.0 over POST). It shares the REST service layer through the
// same tools the assistant uses. It is read-only: the one write tool needs a write-scoped token and confirm: true,
// and what it does is an undoable event. Only API tokens can use it, never a browser session.
func (s *server) mcp(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if p == nil {
		httpx.Fail(w, http.StatusUnauthorized, "unauthenticated", "MCP needs an API token.")
		return
	}
	var req rpcRequest
	if httpx.Decode(r, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		rpcError(w, nil, -32600, "invalid request")
		return
	}
	switch req.Method {
	case "initialize":
		rpcResult(w, req.ID, map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "sofar", "version": "1"}, "instructions": "read-only budget tools. changes need a write token and confirm: true."})
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		rpcResult(w, req.ID, map[string]any{})
	case "tools/list":
		list := []map[string]any{}
		for _, t := range s.Assistant.Tools {
			if t.Write && !hasWrite(p.Scopes) {
				continue
			}
			list = append(list, map[string]any{"name": t.Name, "description": t.Description + " args: " + t.Params, "inputSchema": map[string]any{"type": "object", "additionalProperties": true}})
		}
		rpcResult(w, req.ID, map[string]any{"tools": list})
	case "tools/call":
		var in struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &in) != nil {
			rpcError(w, req.ID, -32602, "invalid params")
			return
		}
		var tool *assistant.Tool
		for i := range s.Assistant.Tools {
			if s.Assistant.Tools[i].Name == in.Name {
				tool = &s.Assistant.Tools[i]
			}
		}
		if tool == nil {
			rpcError(w, req.ID, -32602, "no such tool")
			return
		}
		if tool.Write && !hasWrite(p.Scopes) {
			rpcError(w, req.ID, -32001, "this token is read-only")
			return
		}
		s.Auth.Audit(r.Context(), "token:"+p.ID, "mcp_tool", map[string]any{"tool": in.Name, "write": tool.Write})
		res, err := tool.Run(r.Context(), in.Arguments)
		if err != nil {
			rpcResult(w, req.ID, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": err.Error()}}})
			return
		}
		b, _ := json.Marshal(res)
		rpcResult(w, req.ID, map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}})
	default:
		rpcError(w, req.ID, -32601, "method not found")
	}
}

func withPrincipal(r *http.Request, p *tokens.Principal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalKey, p))
}
