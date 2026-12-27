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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPRegistryAndQueries(t *testing.T) {
	const user = "22222222-2222-4222-8222-222222222222"
	const skill = "hhc-shared-test12345678901234567890"
	const urlName = "https://tools.example.invalid/mcp"
	token := strings.Repeat("x", 36)
	entries := []mcpBinding{{ID: "one", Label: "第一項", Endpoint: urlName, Token: token, Role: "user", Skill: skill, Tool: "first", Choices: []map[string]string{{"target": "a"}, {"target": "b"}}}}
	reg := &mcpRegistry{read: func(path string) ([]byte, error) {
		if path != mcpFile {
			t.Fatal("wrong config")
		}
		return json.Marshal(entries)
	}}
	if len(reg.catalog()) != 1 {
		t.Fatal("registration")
	}
	for _, bad := range []string{"http://tools.example.invalid/mcp", "https://user@tools.example.invalid/mcp", "https://localhost/mcp", "https://tools.example.invalid/mcp?a=b", "https://169.254.169.254/mcp"} {
		entries[0].Endpoint = bad
		if reg.catalog() != nil {
			t.Fatal("bad origin")
		}
	}
	entries[0].Endpoint = urlName
	var calls, connections atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, name := range []string{"first", "second", "unsafe"} {
		server.AddTool(&mcp.Tool{Name: name, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: name != "unsafe"}, InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			if string(request.Params.Arguments) != `{"target":"b"}` {
				t.Error("outside approved choices")
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: name + " ok"}}}, nil
		})
	}
	endpoint := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	defer endpoint.Close()
	target, _ := url.Parse(endpoint.URL)
	reg.transport = localIAM(func(r *http.Request) (*http.Response, error) {
		connections.Add(1)
		if r.URL.String() != urlName || r.Header.Get("Authorization") != "Bearer "+token || len(r.Header.Get("X-HHC-MCP-Actor")) != 64 || r.Header.Get("X-HHC-MCP-Role") == "" || r.Header.Get("Cookie") != "" || strings.Contains(fmt.Sprint(r.Header), user) {
			t.Error("credential boundary")
		}
		rr := r.Clone(r.Context())
		rr.URL.Host = target.Host
		rr.Host = target.Host
		return endpoint.Client().Transport.RoundTrip(rr)
	})
	role, version, choice := "user", "v1", "1"
	admitted := true
	reply := func(raw string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	}
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case webuiLocal + skillsPath + "/id/" + skill:
			return reply(fmt.Sprintf(`{"id":%q,"name":"共用 · 合成","content":"fixture skill","is_active":true,"version_id":%q}`, skill, version))
		case webuiLocal + "/api/v1/auths/":
			return reply(`{"email":"` + user + `@staff.invalid","role":"user","id":"local"}`)
		case accountBase + "/me":
			return reply(fmt.Sprintf(`{"is_active":%t,"id":%q,"permissions":["ai:webui:use"],"roles":[%q]}`, admitted, user, role))
		case "https://model.invalid" + uiBase + "/chat/completions":
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), token) || strings.Contains(string(raw), urlName) || !strings.Contains(string(raw), "fixture skill") {
				t.Error("model boundary")
			}
			return reply(fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":%q}}]}`, choice))
		default:
			t.Error("unregistered service")
			return nil, ErrUnavailable
		}
	})}
	v := accessSession{user: user + "@staff.invalid", access: "test", role: role, localToken: "local", expiry: time.Now().Add(time.Hour)}
	g := &accessGate{origin: uiOrigin, client: client, mcp: reg, desk: &desk{ai: "https://model.invalid", client: client, slots: make(chan struct{}, 32), master: make([]byte, 32)}, sessions: map[string]accessSession{"a": v, "b": v}}
	post := func(session, body string, status int) string {
		r := httptest.NewRequest("POST", "/hhc/mcp", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sid, Value: session})
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("X-Document-Session", tabID(r))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.workspace(w, r, v)
		raw := w.Body.String()
		if status > 0 && w.Code != status {
			t.Errorf("got %d want %d", w.Code, status)
		}
		if strings.Contains(raw, urlName) || strings.Contains(raw, token) {
			t.Error("secret in response")
		}
		return raw
	}
	preview := func(id string) string {
		raw := post("a", `{"id":"`+id+`","question":"fixture"}`, 200)
		var p struct{ Ticket, Choice string }
		if json.Unmarshal([]byte(raw), &p) != nil || p.Ticket == "" || p.Choice != "1" {
			t.Fatal("no preview")
		}
		return fmt.Sprintf(`{"id":%q,"ticket":%q,"choice":%q}`, id, p.Ticket, p.Choice)
	}
	req := preview("one")
	post("b", req, 409)
	post("a", strings.Replace(req, `"choice":"1"`, `"choice":"0"`, 1), 409)
	post("a", req, 409)
	req = preview("one")
	version = "v2"
	post("a", req, 409)
	req = preview("one")
	admitted = false
	post("a", req, 409)
	admitted = true
	choice = "https://invalid.invalid"
	post("a", `{"id":"one","question":"fixture"}`, 422)
	choice = "1"
	req = preview("one")
	if connections.Load() != 0 {
		t.Fatal("server contacted before confirmation")
	}
	var group sync.WaitGroup
	var accepted atomic.Int32
	for range 20 {
		group.Go(func() {
			if strings.Contains(post("a", req, 0), "first ok") {
				accepted.Add(1)
			}
		})
	}
	group.Wait()
	if accepted.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("unexpected count %d/%d", accepted.Load(), calls.Load())
	}
	// A second server binding is added at runtime, without changing any executable.
	next := entries[0]
	next.ID = "two"
	next.Tool = "second"
	next.Label = "第二項"
	next.Role = "admin"
	next.Endpoint = "https://second.example.invalid/mcp"
	base := reg.transport
	reg.transport = localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != next.Endpoint {
			t.Error("wrong destination")
		}
		req := r.Clone(r.Context())
		req.URL.Host = "tools.example.invalid"
		return base.RoundTrip(req)
	})
	entries = append(entries, next)
	if strings.Contains(post("a", "{}", 200), "two") {
		t.Fatal("exposed admin tool")
	}
	post("a", `{"id":"two","question":"test"}`, 403)
	role = "admin"
	v.role = role
	g.sessions["a"] = v
	if !strings.Contains(post("a", preview("two"), 200), "second ok") {
		t.Fatal("configuration change")
	}
	entries[1].Tool = "unsafe"
	post("a", preview("two"), 502)
	if calls.Load() != 2 {
		t.Fatal("unsafe operation")
	}
}
