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
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

func TestDriveMetadataOnly(t *testing.T) {
	for _, bad := range []string{"", "無效' or '1", "a\\b", "secret\nline", strings.Repeat("x", 241)} {
		if _, ok := driveSearch.arguments(bad); ok {
			t.Fatal("unsafe term")
		}
	}
	args, ok := driveSearch.arguments("主日週報")
	if !ok {
		t.Fatal("term")
	}
	var calls atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "search_files", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		var request map[string]any
		if json.Unmarshal(r.Params.Arguments, &request) != nil || len(request) != 3 || request["query"] != "title contains '主日週報'" || request["excludeContentSnippets"] != true || request["pageSize"] != float64(10) {
			t.Error("unexpected arguments")
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"files": []any{map[string]any{"title": "週報", "parentId": "hidden", "snippet": "never forward"}}}}, nil
	})
	endpoint := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	defer endpoint.Close()
	loop, _ := url.Parse(endpoint.URL)
	cfg := driveSearch.config("fixture", "secret")
	verifier := oauth2.GenerateVerifier()
	address, _ := url.Parse(cfg.AuthCodeURL("test", oauth2.S256ChallengeOption(verifier)))
	if address.Query().Get("code_challenge_method") != "S256" || address.Query().Get("scope") != driveSearch.scope {
		t.Fatal("OAuth grant")
	}
	var active atomic.Bool
	active.Store(true)
	grant, refresh := driveSearch.scope, "offline-fixture"
	transport := localIAM(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Cookie") != "" || strings.Contains(fmt.Sprint(r.Header), "X-Hhc") {
			t.Error("browser identity leak")
		}
		if r.URL.String() == cfg.Endpoint.TokenURL {
			if r.FormValue("code_verifier") != verifier || r.FormValue("redirect_uri") != cfg.RedirectURL || r.FormValue("client_secret") != "secret" || r.Header.Get("Authorization") != "" {
				t.Error("invalid exchange")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"access_token":"synthetic","token_type":"Bearer","expires_in":3600,"refresh_token":%q,"scope":%q}`, refresh, grant)))}, nil
		}
		if r.URL.String() != driveSearch.endpoint || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("unexpected provider")
		}
		rr := r.Clone(r.Context())
		rr.URL.Host, rr.Host = loop.Host, loop.Host
		return endpoint.Client().Transport.RoundTrip(rr)
	})
	token, ok := driveSearch.authorize(t.Context(), transport, cfg, "code", verifier, active.Load)
	if !ok {
		t.Fatal("exchange")
	}
	result, ok := driveSearch.read(t.Context(), transport, token, args, active.Load)
	if !ok {
		t.Fatal("MCP read")
	}
	if text, ok := driveSearch.titles(result, token); !ok || text != "1. 週報" {
		t.Fatal("unfiltered metadata")
	}
	refresh = ""
	if _, ok := driveSearch.authorize(t.Context(), transport, cfg, "code", verifier, active.Load); ok {
		t.Fatal("accepted a session-only grant")
	}
	refresh = "offline-fixture"
	grant += " https://www.googleapis.com/auth/drive"
	if _, ok := driveSearch.authorize(t.Context(), transport, cfg, "code", verifier, active.Load); ok {
		t.Fatal("scope escalation")
	}
	active.Store(false)
	if _, ok := driveSearch.read(t.Context(), transport, token, args, active.Load); ok || calls.Load() != 1 {
		t.Fatal("revoked")
	}
}

func TestPersonalMCPIsolation(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	b := mcpBinding{ID: "drive", Label: "雲端檔名", Skill: "hhc-shared-test12345678901234567890", Role: "user", Tool: "search_files", OAuth: &personalOAuth{Provider: "drive", ClientID: "personal-app.apps.googleusercontent.com", ClientSecret: strings.Repeat("x", 35)}}
	reg := &mcpRegistry{links: fixtureStore(t), read: func(string) ([]byte, error) { return json.Marshal([]mcpBinding{b}) }}
	if reg.catalog() == nil {
		t.Fatal("catalog")
	}
	b.Endpoint = "https://evil.invalid/mcp"
	if reg.catalog() != nil {
		t.Fatal("arbitrary destination")
	}
	b.Endpoint = ""
	reply := func(data string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
	}
	var revoked bool
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case accountBase + "/me":
			return reply(fmt.Sprintf(`{"id":%q,"is_active":%t,"permissions":["ai:webui:use"]}`, id, !revoked))
		case webuiLocal + "/api/v1/auths/":
			return reply(fmt.Sprintf(`{"email":"%s@staff.invalid","role":"user","id":"local"}`, id))
		case webuiLocal + skillsPath + "/id/" + b.Skill:
			return reply(fmt.Sprintf(`{"id":%q,"name":"共用 · 測試","content":"fixture","version_id":"1","is_active":true}`, b.Skill))
		}
		t.Error("unexpected Account or model call")
		return nil, ErrUnavailable
	})}
	var exchanges int
	reg.transport = localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != driveSearch.oauth.TokenURL {
			t.Error("unconfirmed tool call")
			return nil, ErrUnavailable
		}
		exchanges++
		return reply(fmt.Sprintf(`{"token_type":"Bearer","access_token":"synthetic-token","refresh_token":"renew-fixture","expires_in":3600,"scope":%q}`, driveSearch.scope))
	})
	g := &accessGate{origin: uiOrigin, client: client, mcp: reg, desk: &desk{slots: make(chan struct{}, 2)}, sessions: map[string]accessSession{}}
	for _, cookie := range []string{"a", "b", "again"} {
		g.sessions[cookie] = accessSession{access: "fixture", role: "user", user: id + "@staff.invalid", localToken: "local", expiry: time.Now().Add(time.Hour), links: &personalLinks{}}
	}
	other := g.sessions["b"]
	other.user = "33333333-3333-4333-8333-333333333333@staff.invalid"
	g.sessions["b"] = other
	call := func(cookie, path, body string, want int) string {
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = "ai.alive.org.tw"
		r.AddCookie(chatCookie(cookie))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("X-Document-Session", tabID(r))
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), b.OAuth.ClientSecret) || strings.Contains(w.Body.String(), "synthetic-token") {
			t.Fatalf("got %d want %d or response exposed secret", w.Code, want)
		}
		return w.Body.String()
	}
	connect := func() {
		var data struct{ Authorize string }
		json.Unmarshal([]byte(call("a", "/hhc/mcp", `{"id":"drive","connection":"connect"}`, 200)), &data)
		u, _ := url.Parse(data.Authorize)
		if u.Host != "accounts.google.com" || u.Query().Get("state") == "" || u.Query().Get("access_type") != "offline" || !strings.Contains(u.Query().Get("prompt"), "consent") {
			t.Fatal("authorization URL")
		}
		cb := "/hhc/connections/callback?code=fixture&state=" + u.Query().Get("state")
		call("again", cb, "", 403)
		call("a", strings.Replace(cb, "/callback", "/canva/callback", 1), "", 403)
		call("a", cb, "", 303)
		call("a", cb, "", 403)
	}
	connect()
	if _, linked, err := reg.links.status(t.Context(), reg.links.owner(other.user, b, driveSearch)); err != nil || linked {
		t.Fatal("wrong account linked")
	}
	const query = `{"id":"drive","question":"週報"}`
	call("again", "/hhc/mcp", query, 200)
	call("again", "/hhc/mcp", `{"id":"drive","connection":"connect"}`, 409)
	var msg struct{ Ticket string }
	json.Unmarshal([]byte(call("a", "/hhc/mcp", query, 200)), &msg)
	if msg.Ticket == "" || exchanges != 1 {
		t.Fatal("missing preview or duplicate consent")
	}
	confirm := fmt.Sprintf(`{"id":"drive","question":"週報","ticket":%q}`, msg.Ticket)
	call("again", "/hhc/mcp", confirm, 409)
	call("a", "/hhc/mcp", `{"id":"drive","connection":"forget"}`, 200)
	call("again", "/hhc/mcp", query, 409)
	connect()
	call("a", "/hhc/mcp", confirm, 409)
	revoked = true
	call("a", "/hhc/mcp", query, 403)
	if _, ok := g.sessions["a"]; ok {
		t.Fatal("revoked identity retained")
	}
}
