package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// A provider client has no ambient Account, worker, or other HHC credentials.
// Resolve the endpoints from an operator-approved definition, never from chat.
type cloudProvider struct {
	endpoint, tool, scope string
	oauth                 oauth2.Endpoint
}

var driveSearch = cloudProvider{
	endpoint: "https://drivemcp.googleapis.com/mcp/v1self",
	tool:     "search_files",
	scope:    "https://www.googleapis.com/auth/drive.metadata.readonly",
	oauth:    oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams},
}

func (p cloudProvider) config(id, secret string) oauth2.Config {
	return oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: uiOrigin + "/hhc/connections/callback", Scopes: []string{p.scope}, Endpoint: p.oauth}
}

type cloudHTTP struct {
	base   http.RoundTripper
	target string
	access string
	active func() bool
}

func (t cloudHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != t.target || !t.active() || (t.access == "" && r.Method != "POST") {
		return nil, ErrUnavailable
	}
	req := r.Clone(r.Context())
	req.Header = make(http.Header)
	req.Host = r.URL.Host
	for _, k := range []string{"Accept", "Content-Type", "Mcp-Protocol-Version", "Mcp-Session-Id", "Last-Event-Id"} {
		if v := r.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	if t.access != "" {
		req.Header.Set("Authorization", "Bearer "+t.access)
	}
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	res.Body = http.MaxBytesReader(nil, res.Body, 256<<10)
	return res, nil
}

func (t cloudHTTP) client() *http.Client {
	return &http.Client{Transport: t, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Discard error bodies and reject broader grants, including a silently
// combined prior grant. No refresh token is sent to an MCP endpoint.
func (p cloudProvider) authorize(ctx context.Context, base http.RoundTripper, cfg oauth2.Config, code, verifier string, active func() bool) (*oauth2.Token, bool) {
	if cfg.Endpoint != p.oauth || cfg.RedirectURL != uiOrigin+"/hhc/connections/callback" || code == "" || verifier == "" {
		return nil, false
	}
	tr := cloudHTTP{base, p.oauth.TokenURL, "", active}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, tr.client())
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil || tok.RefreshToken == "" || tok.Type() != "Bearer" || tok.Extra("scope") != p.scope || !tok.Valid() || tok.Expiry.IsZero() || !active() {
		return nil, false
	}
	return tok, true
}

func (p cloudProvider) read(ctx context.Context, base http.RoundTripper, tok *oauth2.Token, args map[string]any, active func() bool) (*mcp.CallToolResult, bool) {
	if tok == nil || !tok.Valid() || tok.Extra("scope") != p.scope || !active() {
		return nil, false
	}
	tr := cloudHTTP{base, p.endpoint, tok.AccessToken, active}
	return readMCP(ctx, tr.client(), p.endpoint, p.tool, args, 5, active)
}

// The user supplies a title fragment only. Never interpret it as a Drive query.
func driveArgs(term string) (map[string]any, bool) {
	if strings.TrimSpace(term) == "" || len(term) > 240 || !utf8.ValidString(term) || strings.ContainsAny(term, "'\\") || strings.IndexFunc(term, unicode.IsControl) >= 0 {
		return nil, false
	}
	return map[string]any{"query": "title contains '" + term + "'", "pageSize": 10, "excludeContentSnippets": true}, true
}

func driveTitles(result *mcp.CallToolResult, tok *oauth2.Token) (string, bool) {
	if result == nil || result.IsError || tok == nil || tok.AccessToken == "" {
		return "", false
	}
	var body []byte
	if result.StructuredContent != nil {
		body, _ = json.Marshal(result.StructuredContent)
	} else if len(result.Content) == 1 {
		if item, ok := result.Content[0].(*mcp.TextContent); ok {
			body = []byte(item.Text)
		}
	}
	var response struct{ Files []struct{ Title string } }
	if len(body) > 256<<10 || json.Unmarshal(body, &response) != nil || response.Files == nil || len(response.Files) > 10 {
		return "", false
	}
	var out strings.Builder
	for i, file := range response.Files {
		if file.Title == "" || len(file.Title) > 512 || strings.IndexFunc(file.Title, unicode.IsControl) >= 0 || strings.Contains(file.Title, tok.AccessToken) || tok.RefreshToken != "" && strings.Contains(file.Title, tok.RefreshToken) {
			return "", false
		}
		fmt.Fprintf(&out, "%d. %s\n", i+1, file.Title)
	}
	if out.Len() == 0 {
		return "沒有符合的檔名。", true
	}
	return strings.TrimSpace(out.String()), true
}
