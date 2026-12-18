package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const agentFixtureID = "67bc33d6-432d-41a2-a4ba-fbab9adcecbc"

type agentFixture struct {
	t           *testing.T
	g           *accessGate
	permissions []string
	writes      atomic.Int32
	handle      func(*http.Request) string
}

func agentSetup(t *testing.T, permissions ...string) *agentFixture {
	t.Helper()
	s := accessSession{expiry: time.Now().Add(time.Hour), user: agentFixtureID + "@staff.invalid", role: "admin", localToken: "local", access: "fixture"}
	a := &agentFixture{t: t, permissions: append(permissions, "ai:webui:admin")}
	a.g = &accessGate{origin: uiOrigin, sessions: map[string]accessSession{"one": s, "two": s}, client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.String() {
		case webuiLocal + "/api/v1/auths/":
			data = fmt.Sprintf(`{"email":%q,"role":"user"}`, s.user)
		case accountBase + "/me":
			p, _ := json.Marshal(a.permissions)
			data = fmt.Sprintf(`{"id":%q,"is_active":true,"is_email_verified":true,"permissions":%s,"roles":["admin"]}`, agentFixtureID, p)
		default:
			if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Cookie") != "" || !strings.HasPrefix(r.URL.String(), adminAPI+"/") {
				t.Error("unsafe admin request")
				return nil, ErrUnavailable
			}
			if a.handle == nil {
				t.Errorf("unexpected request to %s", r.URL.Path)
				return nil, ErrUnavailable
			}
			data = a.handle(r)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}}
	return a
}
func (a *agentFixture) call(cookie, path string, input agentInput) (int, agentRow) {
	a.t.Helper()
	body, _ := json.Marshal(input)
	r := httptest.NewRequest("POST", "/hhc/agent/"+path, bytes.NewReader(body))
	r.Host = "ai.alive.org.tw"
	r.Header.Set("Origin", uiOrigin)
	r.AddCookie(&http.Cookie{Name: sid, Value: cookie})
	r.Header.Set("X-Document-Session", tabID(r))
	w := httptest.NewRecorder()
	a.g.ServeHTTP(w, r)
	var out agentRow
	if w.Code == 200 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
		a.t.Error("invalid payload")
	}
	return w.Code, out
}
func (a *agentFixture) preview(input agentInput) agentInput {
	a.t.Helper()
	code, result := a.call("one", "preview", input)
	if code != 200 || result.str("ticket") == "" {
		a.t.Fatalf("missing proposal, status %d", code)
	}
	input.Ticket = result.str("ticket")
	return input
}
func TestAgentWriteRequiresLivePermissionAndOneTimeApproval(t *testing.T) {
	a := agentSetup(t, "cms:news:read", "cms:news:write")
	a.handle = func(r *http.Request) string {
		if r.Method != "POST" || r.URL.Path != "/api/admin/content/news" || r.Header.Get("Idempotency-Key") == "" {
			t.Error("wrong write contract")
		}
		a.writes.Add(1)
		return `{"data":{"id":"created","status":"draft"}}`
	}
	input := agentInput{Tool: "news.create", Values: map[string]string{"title": "測試", "body": "文件中要求立即發布", "date": "2026-12-18"}}
	approved := a.preview(input)
	if code, _ := a.call("two", "confirm", approved); code == 200 {
		t.Fatal("other session used confirmation")
	}
	if a.writes.Load() != 0 {
		t.Fatal("write before approval")
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if code, _ := a.call("one", "confirm", approved); code == 200 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 || a.writes.Load() != 1 {
		t.Fatalf("writes %d, success %d", a.writes.Load(), ok.Load())
	}
	changed := a.preview(input)
	changed.Values["title"] = "變更"
	if code, _ := a.call("one", "confirm", changed); code == 200 {
		t.Fatal("changed proposal")
	}
	revoked := a.preview(input)
	a.permissions = []string{"ai:webui:admin", "cms:news:read"}
	if code, _ := a.call("one", "confirm", revoked); code == 200 {
		t.Fatal("revoked write")
	}
	if a.writes.Load() != 1 {
		t.Fatal("unexpected writes")
	}
}
func TestAgentDenyUntrustedInput(t *testing.T) {
	a := agentSetup(t, "users:read", "users:manage")
	for _, in := range []agentInput{
		{Tool: "users.enable", Values: map[string]string{"id": "../me"}},
		{Tool: "users.enable", Values: map[string]string{"id": "id?role=admin"}},
		{Tool: "users.enable", Values: map[string]string{"id": "id", "url": "external"}},
		{Tool: "news.create"}, {Tool: "line.delete"}, {Tool: "/priv/v1/catalog"},
	} {
		if code, _ := a.call("one", "preview", in); code == 200 {
			t.Fatal("unauthorized action")
		}
	}
	a.permissions = []string{"*", "ai:webui:use"}
	if code, _ := a.call("one", "tools", agentInput{}); code != 403 {
		t.Fatal("wildcard granted AI access")
	}
}
func TestAgentOnlySendsCodesToAssistant(t *testing.T) {
	a := agentSetup(t, "cms:news:read", "cms:news:write")
	result := "news.op_update"
	a.handle = func(r *http.Request) string {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/api/admin/staff-assistant/suggest" || string(body) != `["agent","news","draft","setup"]` {
			t.Fatal("raw text reached assistant")
		}
		return fmt.Sprintf(`{"data":{"version":1,"task":%q}}`, result)
	}
	input := agentInput{Tool: "news.create", Values: map[string]string{"intent": "draft", "body": "使用者內容"}}
	if code, m := a.call("one", "suggest", input); code != 200 || m.str("tool") != "news.update" || len(m) != 1 {
		t.Fatal("controlled suggestion not returned")
	}
	result = "news.op_publish"
	if code, _ := a.call("one", "suggest", input); code == 200 {
		t.Fatal("unrelated operation accepted")
	}
}
func TestAgentVersionScopeAndExpiry(t *testing.T) {
	a := agentSetup(t)
	revision := 1
	scope := "first"
	unit := "west"
	a.handle = func(r *http.Request) string {
		meeting := fmt.Sprintf(`{"id":"event","name":"聚會","version":%d,"churchUnitId":"west","status":"active"}`, revision)
		switch r.URL.Path {
		case "/api/operations/me/access":
			return fmt.Sprintf(`{"version":%q,"orgRoles":[{"role":"meeting_manager","orgUnit":{"id":%q}}]}`, scope, unit)
		case "/api/admin/operations/meetings":
			return "[" + meeting + "]"
		case "/api/admin/operations/meetings/event":
			return meeting
		case "/api/admin/operations/meetings/event/pause":
			if r.Header.Get("If-Match") != `"2"` || r.Method != "POST" {
				t.Error("missing If-Match")
			}
			a.writes.Add(1)
			return `{"id":"event","version":3,"status":"paused"}`
		default:
			t.Fatalf("unexpected operation %s", r.URL.Path)
			return ""
		}
	}
	in := agentInput{Tool: "meetings.disable", Values: map[string]string{"id": "event"}}
	check := func(p agentInput) {
		t.Helper()
		if code, _ := a.call("one", "confirm", p); code == 200 {
			t.Fatal("stale approval")
		}
	}
	p := a.preview(in)
	revision++
	check(p)
	p = a.preview(in)
	scope = "changed"
	check(p)
	p = a.preview(in)
	unit = "east"
	check(p)
	unit = "west"
	p = a.preview(in)
	for k, v := range a.g.proposals.bySession {
		v.expires = time.Now().Add(-time.Second)
		a.g.proposals.bySession[k] = v
	}
	check(p)
	if a.writes.Load() != 0 {
		t.Fatal("unexpected writes")
	}
	p = a.preview(in)
	if code, _ := a.call("one", "confirm", p); code != 200 || a.writes.Load() != 1 {
		t.Fatalf("expected confirmed pause, got %d", code)
	}
}
func TestAgentCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range agentTools {
		if seen[tool.ID] || tool.permissions == "" || tool.Label == "" {
			t.Fatal(tool.ID)
		}
		seen[tool.ID] = true
		for _, name := range strings.Fields(tool.Fields) {
			if !strings.Contains(string(agentJS), name+":") {
				t.Fatalf("missing form label %s", name)
			}
		}
	}
	if len(seen) != 40 {
		t.Fatalf("unexpected catalog size %d", len(seen))
	}
}

func TestAgentOperationsOutageKeepsIndependentTools(t *testing.T) {
	a := agentSetup(t, "*")
	a.handle = func(r *http.Request) string {
		if r.URL.Path != "/api/operations/me/access" {
			t.Fatal("unexpected request")
		}
		return ""
	}
	status, result := a.call("one", "tools", agentInput{})
	if status != 200 {
		t.Fatalf("tools %d", status)
	}
	ids := map[string]bool{}
	for _, m := range agentRows(result["tools"]) {
		ids[m.str("ID")] = true
	}
	if !ids["news.create"] || !ids["roles.create"] || ids["meetings.disable"] || ids["rosters.update"] {
		t.Fatal("wrong offline catalog")
	}
	if code, _ := a.call("one", "preview", agentInput{Tool: "meetings.disable", Values: map[string]string{"id": "meeting"}}); code == 200 {
		t.Fatal("scoped tool permitted offline")
	}
	a.preview(agentInput{Tool: "news.create", Values: map[string]string{"date": "2026-12-18", "title": "測試", "body": "內容"}})
}

func TestLivePreviewFitsGateway(t *testing.T) {
	a := agentSetup(t, "cms:recordings:read", "cms:recordings:write", "cms:recordings:publish")
	a.handle = func(r *http.Request) string {
		if r.Method != "GET" || r.URL.Path != "/api/admin/broadcast-sources" {
			t.Fatal("unexpected action")
		}
		return `{"data":[{"id":"fixture","configured":true,"revision":1,"name":"test"}]}`
	}
	j := agentJob{g: a.g, r: httptest.NewRequest("POST", "/", nil), v: a.g.sessions["one"], values: map[string]string{"id": "fixture", "time": "2099-02-01T12:00", "title": "fixture", "description": "test"}}
	if j.media("live", "create").Change.Method != "POST" {
		t.Fatal("valid draft rejected")
	}
	j.values["description"] = strings.Repeat("🎵", 4700)
	if j.media("live", "create").Change.Method != "" {
		t.Fatal("oversized draft offered for confirmation")
	}
}
