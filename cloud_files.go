package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Use a request-local MCP tool. The remote suites require broader grants
// than a Drive metadata lookup or a delegated OneDrive file search.
func (p cloudProvider) searchNames(ctx context.Context, base http.RoundTripper, access string, args map[string]any, active func() bool) (*mcp.CallToolResult, bool) {
	term, ok := args["query"].(string)
	if !ok || len(args) != 1 || !active() {
		return nil, false
	}
	if _, valid := p.arguments(term); !valid {
		return nil, false
	}
	var endpoint string
	switch p.tool {
	case "search_files":
		q := url.Values{"q": {"trashed = false and name contains '" + term + "'"}, "fields": {"files(name)"}, "pageSize": {"10"}}
		endpoint = "https://www.googleapis.com/drive/v3/files?" + q.Encode()
	case "onedrive_search_names":
		endpoint = "https://graph.microsoft.com/v1.0/me/drive/root/search(q='" + url.PathEscape(term) + "')?$select=name&$top=10"
	default:
		return nil, false
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "hhc-drive-names", Version: "1"}, &mcp.ServerOptions{Logger: slog.New(slog.DiscardHandler)})
	server.AddTool(&mcp.Tool{Name: p.tool, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]string{"type": "string"}}, "required": []string{"query"}, "additionalProperties": false}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var fields map[string]string
		if json.Unmarshal(req.Params.Arguments, &fields) != nil || len(fields) != 1 || fields["query"] != term || !active() {
			return nil, ErrUnavailable
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, ErrUnavailable
		}
		tr := cloudHTTP{base, endpoint, access, active}
		res, err := tr.client().Do(r)
		if err != nil {
			return nil, ErrUnavailable
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || !active() {
			return nil, ErrUnavailable
		}
		var data struct{ Value, Files []struct{ Name string } }
		body, err := io.ReadAll(res.Body)
		if err != nil || json.Unmarshal(body, &data) != nil {
			return nil, ErrUnavailable
		}
		if p.tool == "search_files" {
			data.Value = data.Files
		}
		if data.Value == nil || len(data.Value) > 10 {
			return nil, ErrUnavailable
		}
		files := make([]map[string]string, 0, len(data.Value))
		for _, v := range data.Value {
			files = append(files, map[string]string{"title": v.Name})
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"files": files}}, nil
	})
	local, remote := mcp.NewInMemoryTransports()
	session, err := server.Connect(ctx, local, nil)
	if err != nil {
		return nil, false
	}
	defer session.Close()
	return callReadTool(ctx, remote, p.tool, args, 1, active)
}
