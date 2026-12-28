package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGatewayBeforeWorkspace(t *testing.T) {
	g := &accessGate{origin: uiOrigin, sessions: map[string]accessSession{}}
	h := gatewayOnly(g)
	for _, p := range []string{"/", "/api/chat/completions", "/_app/immutable/chunks/abc.js", "/priv/v1/webui/models", "/hhc/files", "/hhc/files/list", "/hhc/workspace.js", "/hhc/agent.js", "/hhc/agent/confirm", "/ws/socket.io/"} {
		for _, via := range []bool{false, true} {
			req := httptest.NewRequest("GET", p, nil)
			if via {
				req.Header.Set("X-HHC-WebUI-Origin", uiOrigin)
			}
			req.Header.Set(trustedRole, "admin")
			req.Header.Set(trustedUser, "forged")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if via && p == "/" {
				if w.Code != 302 || !strings.HasPrefix(w.Header().Get("Location"), accountBase+"/oauth/authorize?") {
					t.Fatal("unexpected challenge")
				}
			} else if w.Code != 403 {
				t.Fatalf("%s %v %d", p, via, w.Code)
			}
		}
	}
}
func TestSeparateChallengeBudget(t *testing.T) {
	g := &accessGate{sessions: map[string]accessSession{}}
	for range 512 {
		g.sessions[opaque()] = accessSession{state: "pending", expiry: time.Now().Add(time.Minute)}
	}
	if g.store(httptest.NewRecorder(), accessSession{state: "more"}) || !g.store(httptest.NewRecorder(), accessSession{access: "active", expiry: time.Now().Add(time.Minute)}) {
		t.Fatal("pending login saturation blocked completing a session")
	}
}
func TestAuthenticatedShell(t *testing.T) {
	for _, path := range []string{"/", "/auth", "/c/test", "/settings/personalization", "/api/html", "/static/logo"} {
		req := httptest.NewRequest("GET", path, nil)
		req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, workspaceInfo{tab: strings.Repeat("a", 64), admin: true, files: true}))
		resp := &http.Response{Request: req, StatusCode: 200, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}, "Set-Cookie": {"token=local"}}, Body: io.NopCloser(strings.NewReader("<html><head></head><body>Open WebUI</body></html>"))}
		if err := attachWorkspace(resp); err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		injected := strings.Contains(string(raw), `src="/hhc/workspace.js"`)
		if (path == "/" || path == "/auth" || path == "/c/test" || path == "/settings/personalization") != injected || resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Cache-Control") != "private, no-store" || !strings.Contains(string(raw), "Open WebUI") {
			t.Fatal(path)
		}
	}
}
func TestBoundWorkspaceActions(t *testing.T) {
	g := &accessGate{origin: uiOrigin}
	for _, tc := range []struct {
		path, method, role string
		same               bool
		want               int
	}{
		{"/hhc/agent.js", "GET", "user", true, 403}, {"/hhc/agent.js", "GET", "admin", true, 200},
		{"/hhc/agent/confirm", "POST", "user", true, 403}, {"/hhc/agent/confirm", "POST", "admin", false, 403},
		{"/hhc/check", "POST", "user", true, 200}, {"/hhc/check", "POST", "user", false, 403},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.AddCookie(&http.Cookie{Name: sid, Value: opaque()})
		r.Header.Set("Origin", uiOrigin)
		if tc.same {
			r.Header.Set("X-Document-Session", tabID(r))
		}
		w := httptest.NewRecorder()
		g.workspace(w, r, accessSession{role: tc.role})
		if w.Code != tc.want {
			t.Error(tc, w.Code)
		}
	}
}
