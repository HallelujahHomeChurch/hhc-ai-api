package main

import (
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
		calls.Add(1)
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Scheme != "https" || r.URL.Host != "www.googleapis.com" || r.URL.Path != "/drive/v3/files" || r.Header.Get("Authorization") != "Bearer synthetic" ||
			len(q) != 3 || q.Get("q") != "trashed = false and name contains '主日週報'" || q.Get("fields") != "files(name)" || q.Get("pageSize") != "10" {
			t.Error("unexpected Drive lookup")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"files":[{"name":"週報","snippet":"never forward","id":"hidden"}]}`))}, nil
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
	reg := &mcpRegistry{links: fixtureStore(t), read: func(path string) ([]byte, error) {
		switch path {
		case mcpFile:
			return json.Marshal([]mcpBinding{b})
		case mcpDir + "google-client-secret":
			return []byte(b.OAuth.ClientSecret), nil
		default:
			t.Fatal("unexpected secret")
			return nil, ErrUnavailable
		}
	}}
	if reg.catalog() == nil {
		t.Fatal("catalog")
	}
	b.Endpoint = "https://evil.invalid/mcp"
	if reg.catalog() != nil {
		t.Fatal("arbitrary destination")
	}
	b.Endpoint = ""
	activateFixture(t, reg)
	reply := func(data string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
	}
	var revoked bool
	caller := id
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case accountBase + "/me":
			return reply(fmt.Sprintf(`{"id":%q,"is_active":%t,"permissions":["ai:webui:use"]}`, caller, !revoked))
		case webuiLocal + "/api/v1/auths/":
			return reply(fmt.Sprintf(`{"email":"%s@staff.invalid","role":"user","id":"local"}`, caller))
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
	if _, err := reg.links.db.Exec("UPDATE ai_mcp_registry SET revision=revision+1, enabled='{}'"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(call("a", "/hhc/mcp", "{}", 200), "forgetOnly") {
		t.Fatal("owner cannot disconnect disabled tool")
	}
	caller = strings.TrimSuffix(other.user, "@staff.invalid")
	if strings.TrimSpace(call("b", "/hhc/mcp", "{}", 200)) != "[]" {
		t.Fatal("cross-account grant visible")
	}
	call("b", "/hhc/mcp", `{"id":"drive","connection":"forget"}`, 409)
	caller = id
	call("a", "/hhc/mcp", query, 409)
	call("a", "/hhc/mcp", `{"id":"drive","connection":"connect"}`, 409)
	call("a", "/hhc/mcp", `{"id":"drive","connection":"forget"}`, 200)
	if strings.TrimSpace(call("a", "/hhc/mcp", "{}", 200)) != "[]" {
		t.Fatal("inactive grant visible")
	}
	activateFixture(t, reg)
	call("again", "/hhc/mcp", query, 409)
	var pending struct{ Authorize string }
	json.Unmarshal([]byte(call("a", "/hhc/mcp", `{"id":"drive","connection":"connect"}`, 200)), &pending)
	urlPending, _ := url.Parse(pending.Authorize)
	activateFixture(t, reg)
	call("a", "/hhc/connections/callback?code=fixture&state="+urlPending.Query().Get("state"), "", 403)
	if exchanges != 1 {
		t.Fatal("stale callback accepted")
	}
	connect()
	call("a", "/hhc/mcp", confirm, 409)
	revoked = true
	call("a", "/hhc/mcp", query, 403)
	if _, ok := g.sessions["a"]; ok {
		t.Fatal("revoked identity retained")
	}
}
