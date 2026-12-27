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

// Work IQ Ask can reach resources beyond OneDrive. Bind one in-process
// MCP tool to this request's delegated Files.Read token and approved term.
func oneDriveRead(ctx context.Context, base http.RoundTripper, access string, args map[string]any, active func() bool) (*mcp.CallToolResult, bool) {
	term, ok := args["query"].(string)
	if !ok || len(args) != 1 || !active() {
		return nil, false
	}
	if _, valid := (cloudProvider{tool: "onedrive_search_names"}).arguments(term); !valid {
		return nil, false
	}
	const name = "onedrive_search_names"
	server := mcp.NewServer(&mcp.Implementation{Name: "hhc-onedrive", Version: "1"}, &mcp.ServerOptions{Logger: slog.New(slog.DiscardHandler)})
	server.AddTool(&mcp.Tool{Name: name, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]string{"type": "string"}}, "required": []string{"query"}, "additionalProperties": false}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var fields map[string]string
		if json.Unmarshal(req.Params.Arguments, &fields) != nil || len(fields) != 1 || fields["query"] != term || !active() {
			return nil, ErrUnavailable
		}
		endpoint := "https://graph.microsoft.com/v1.0/me/drive/root/search(q='" + url.PathEscape(term) + "')?$select=name&$top=10"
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
		var data struct{ Value []struct{ Name string } }
		body, err := io.ReadAll(res.Body)
		if err != nil || json.Unmarshal(body, &data) != nil || data.Value == nil || len(data.Value) > 10 {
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
	return callReadTool(ctx, remote, name, args, 1, active)
}
