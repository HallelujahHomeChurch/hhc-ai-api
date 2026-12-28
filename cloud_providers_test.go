package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

const tenantFixture = "11111111-1111-4111-8111-111111111111"

var oneFixture = personalOAuth{Provider: "onedrive", Tenant: tenantFixture, ClientID: "22222222-2222-4222-8222-222222222222", ClientSecret: strings.Repeat("x", 35)}
var canvaFixture = personalOAuth{Provider: "canva", ClientID: "synthetic-canva", ClientSecret: strings.Repeat("y", 35)}

func TestCloudOffline(t *testing.T) {
	s := fixtureStore(t)
	ctx := t.Context()
	active := func() bool { return true }
	for _, a := range []personalOAuth{oneFixture, canvaFixture} {
		p := a.provider()
		b := mcpBinding{Tool: p.tool, OAuth: &a}
		if !b.personalValid() || p.accepts(p.scope+" extra") {
			t.Fatal("provider policy")
		}
		cfg := p.config(a.ClientID, a.ClientSecret)
		u, err := url.Parse(p.authURL(cfg, &personalGrant{state: "state", verifier: oauth2.GenerateVerifier()}))
		if err != nil || u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("redirect_uri") != uiOrigin+"/hhc/connections/"+a.Provider+"/callback" {
			t.Fatal("ambiguous callback")
		}
		if a.Provider == "onedrive" && u.Query().Get("scope") != "https://graph.microsoft.com/Files.Read offline_access" {
			t.Fatal("missing delegated access")
		}
		if a.Provider == "canva" && (u.Query().Get("scope") != "design:meta:read" || u.Query().Get("resource") != p.endpoint) {
			t.Fatal("design metadata scope")
		}
		calls := 0
		tr := localIAM(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != p.oauth.TokenURL || r.Method != "POST" {
				t.Error("unexpected exchange")
			}
			if a.Provider == "canva" {
				id, secret, ok := r.BasicAuth()
				if r.FormValue("resource") != canvaMCP || !ok || id != a.ClientID || secret != a.ClientSecret || r.FormValue("client_secret") != "" {
					t.Error("client authentication")
				}
			} else if r.FormValue("client_secret") != a.ClientSecret || r.Header.Get("Authorization") != "" {
				t.Error("wrong tenant authentication")
			}
			if calls == 2 && r.FormValue("refresh_token") != "offline-fixture" {
				t.Error("missing refresh")
			}
			data := fmt.Sprintf(`{"access_token":"fixture-access","token_type":"Bearer","refresh_token":"offline-fixture","expires_in":3600,"scope":%q}`, p.scope)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(data))}, nil
		})
		tok, ok := p.authorize(ctx, tr, cfg, "code", "verifier", active)
		if !ok {
			t.Fatal("consent")
		}
		tok.Expiry = time.Now().Add(-time.Minute)
		key := s.owner("alice", b, p)
		gen, err := s.reset(ctx, key, true)
		if err != nil || !s.link(ctx, key, gen, tok, 0) {
			t.Fatal("link")
		}
		next, ok := s.use(ctx, key, gen, p, cfg, tr, active)
		if !ok || calls != 2 || next.RefreshToken != "" || next.Extra("scope") != p.scope {
			t.Fatal("refresh")
		}
		other := canvaFixture
		if a.Provider == "canva" {
			other = oneFixture
		}
		otherKey := s.owner("alice", mcpBinding{OAuth: &other}, other.provider())
		if _, ok := s.use(ctx, otherKey, gen, other.provider(), other.provider().config(other.ClientID, other.ClientSecret), tr, active); ok || calls != 2 {
			t.Fatal("grant reused across providers")
		}
		a.Tenant = "organizations"
		if b.personalValid() {
			t.Fatal("unscoped tenant")
		}
	}
}

func TestOneDriveMCP(t *testing.T) {
	p := oneFixture.provider()
	for _, term := range []string{"../other", "file?x", "%20", "*", "x')"} {
		if _, ok := p.arguments(term); ok {
			t.Fatal("invalid literal")
		}
	}
	args, _ := p.arguments("主日 週報")
	calls := 0
	tr := localIAM(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.Host != "graph.microsoft.com" || r.URL.Path != "/v1.0/me/drive/root/search(q='主日 週報')" || r.URL.RawQuery != "$select=name&$top=10" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong Graph request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"value":[{"name":"週報","webUrl":"private","snippet":"never"}],"@odata.nextLink":"https://untrusted.invalid"}`))}, nil
	})
	token := (&oauth2.Token{AccessToken: "fixture"}).WithExtra(map[string]any{"scope": p.scope})
	result, ok := p.read(t.Context(), tr, token, args, func() bool { return true })
	if !ok {
		t.Fatal("MCP read")
	}
	text, ok := p.titles(result, token)
	if !ok || text != "1. 週報" || calls != 1 {
		t.Fatal("title filter")
	}
	if _, ok := p.read(t.Context(), tr, token, args, func() bool { return false }); ok || calls != 1 {
		t.Fatal("revoked")
	}
}

func TestCanvaMCP(t *testing.T) {
	p := canvaFixture.provider()
	args, _ := p.arguments("週報")
	server := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "search-designs", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var a map[string]string
		if json.Unmarshal(r.Params.Arguments, &a) != nil || a["query"] != "週報" || a["sort_by"] != "relevance" || len(a) != 3 {
			t.Error("search parameters")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"results":[{"title":"週報","id":"private","url":"private","text":"never"}]}`}}}, nil
	})
	endpoint := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	defer endpoint.Close()
	loop, _ := url.Parse(endpoint.URL)
	tr := localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.canva.com/connect/v1/mcp" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("MCP bearer")
		}
		rr := r.Clone(r.Context())
		rr.URL.Host, rr.Host = loop.Host, loop.Host
		return endpoint.Client().Transport.RoundTrip(rr)
	})
	tok := (&oauth2.Token{AccessToken: "fixture"}).WithExtra(map[string]any{"scope": p.scope})
	result, ok := p.read(t.Context(), tr, tok, args, func() bool { return true })
	if !ok {
		t.Fatal("MCP read")
	}
	text, ok := p.titles(result, tok)
	if !ok || text != "1. 週報" {
		t.Fatal("design title filter")
	}
}
