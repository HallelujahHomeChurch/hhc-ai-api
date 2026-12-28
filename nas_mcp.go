package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type nasToolResult struct {
	Files []nasChoice `json:"files,omitempty"`
	Text  string      `json:"text,omitempty"`
}

// Keep the downloaded bytes on the server side of the tool. Personal and
// service sessions use the same one-use selection and document converter.
func (s *nasSession) readText(ctx context.Context, d *desk, owner, handle string) (string, error) {
	src, err := s.read(ctx, owner, handle)
	if err != nil {
		return "", err
	}
	defer clear(src.Data)
	if !s.allowed(ctx) {
		return "", ErrUnavailable
	}
	preview, err := d.convert(ctx, src)
	return preview.Text, err
}

// Expose only this request's operation on a private transport. Bind the
// existing DSM session, selected root and Account+tab identity by closure.
// A tool cannot choose a root, supply a path, authenticate or call the model.
func (s *nasSession) nasTool(ctx context.Context, d *desk, owner, name, value string) (nasToolResult, error) {
	if !s.service || owner != s.owner || d == nil || ctx.Err() != nil || s.life.Err() != nil {
		return nasToolResult{}, ErrUnavailable
	}
	var field string
	switch name {
	case "nas_search":
		field = "query"
		value = strings.TrimSpace(value)
		if !validNASQuery(value) {
			return nasToolResult{}, ErrUnavailable
		}
	case "nas_read":
		field = "handle"
		if !nasToken.MatchString(value) {
			return nasToolResult{}, ErrUnavailable
		}
	default:
		return nasToolResult{}, ErrUnavailable
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "hhc-nas", Version: "1"}, &mcp.ServerOptions{Logger: slog.New(slog.DiscardHandler)})
	tool := &mcp.Tool{Name: name, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{field: map[string]string{"type": "string"}},
			"required": []string{field}, "additionalProperties": false}}
	active := func() bool { return ctx.Err() == nil && s.life.Err() == nil }
	server.AddTool(tool, func(call context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var input map[string]string
		if json.Unmarshal(req.Params.Arguments, &input) != nil || len(input) != 1 || input[field] != value || !active() {
			return nil, ErrUnavailable
		}
		// Propagate both HTTP cancellation and SDK cancellation to DSM and
		// the converter. The session methods perform live permission checks.
		work, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(call, cancel)
		defer stop()
		var output map[string]any
		if name == "nas_search" {
			files, err := s.search(work, owner, input[field])
			if err != nil {
				return nil, ErrUnavailable
			}
			output = map[string]any{"files": files}
		} else {
			text, err := s.readText(work, d, owner, input[field])
			if err != nil {
				return nil, ErrUnavailable
			}
			output = map[string]any{"text": text}
		}
		if !s.allowed(work) {
			return nil, ErrUnavailable
		}
		return &mcp.CallToolResult{StructuredContent: output}, nil
	})
	local, remote := mcp.NewInMemoryTransports()
	session, err := server.Connect(ctx, local, nil)
	if err != nil {
		return nasToolResult{}, ErrUnavailable
	}
	defer session.Close()
	result, ok := callReadTool(ctx, remote, name, map[string]string{field: value}, 1, active)
	if !ok {
		return nasToolResult{}, ErrUnavailable
	}
	var out nasToolResult
	raw, err := json.Marshal(result.StructuredContent)
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &out) != nil ||
		(name == "nas_search" && (out.Files == nil || len(out.Files) > 50 || out.Text != "")) ||
		(name == "nas_read" && (out.Files != nil || out.Text == "" || len(out.Text) > 120000)) {
		return nasToolResult{}, ErrUnavailable
	}
	return out, nil
}
