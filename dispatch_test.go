package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPrivateDispatchBoundary(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	ledger := &fakeLedger{}
	s, err := configure(func(k string) string { return env[k] }, ledger)
	if err != nil {
		t.Fatal(err)
	}
	rt := s.routes["webui"]
	const one = `{"type":"function_call","name":"select_action","arguments":"{\"choice\":1,\"query\":\"週報\"}"}`
	result := one
	rt.send = func(ctx context.Context, provider string, payload []byte) (Result, error) {
		var m struct {
			Tools []struct {
				Name   string
				Strict bool
			}
			Parallel bool   `json:"parallel_tool_calls"`
			Choice   string `json:"tool_choice"`
		}
		if json.Unmarshal(payload, &m) != nil || len(m.Tools) != 1 || m.Tools[0].Name != "select_action" || !m.Tools[0].Strict || m.Parallel || m.Choice != "required" {
			t.Fatal("uncontrolled tool")
		}
		if provider == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
		}
		return Result{Status: 200, Body: []byte(`{"status":"completed","usage":{"input_tokens":100,"output_tokens":32},"output":[` + result + `]}`)}, nil
	}
	s.routes["webui"] = rt
	send := func(data string, actor bool, want int) string {
		r := httptest.NewRequest("POST", dispatchAPI, strings.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+rt.token)
		if actor {
			r.Header.Set("X-HHC-AI-Actor", strings.Repeat("a", 64))
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("dispatch got %d want %d", w.Code, want)
		}
		return w.Body.String()
	}
	const valid = `{"model":"hhc-chat","messages":[{"role":"user","content":"週報"}],"max_tokens":512}`
	send(valid, false, 400)
	for _, bad := range []string{strings.Replace(valid, "512", "513", 1), strings.Replace(valid, "512", "512,\"stream\":true", 1), strings.Replace(valid, "512", "512,\"tools\":[]", 1)} {
		send(bad, true, 400)
	}
	if len(ledger.attempts) != 0 {
		t.Fatal("billed invalid request")
	}
	if !strings.Contains(send(valid, true, 200), `"choice":1`) || len(ledger.attempts) != 2 {
		t.Fatal("fallback or call missing")
	}
	for _, bad := range []string{one + "," + one, strings.Replace(one, "select_action", "confirm", 1), strings.Replace(one, "1,", "null,", 1), `{"type":"message"}`, ""} {
		result = bad
		send(valid, true, 502)
	}
}

func TestDispatchSessionAndSkill(t *testing.T) {
	const uid = "22222222-2222-4222-8222-222222222222"
	const shared = "hhc-shared-test12345678901234567890"
	const ai = "https://model.invalid"
	role, version := "user", "a"
	grant := true
	pick := dispatchCall{Choice: 1, Query: "週報"}
	var calls, answers int
	var beforeReply func()
	response := func(raw string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	}
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case webuiLocal + "/api/v1/auths/":
			return response(`{"email":"` + uid + `@staff.invalid","role":"user","id":"local"}`)
		case accountBase + "/me":
			return response(fmt.Sprintf(`{"id":%q,"is_active":%t,"is_email_verified":true,"permissions":["ai:webui:use"],"roles":[%q]}`, uid, grant, role))
		case adminAPI + "/operations/me/access":
			if role != "admin" || r.Method != "GET" {
				t.Fatal("unauthorized admin call")
			}
			return response(`{"version":1}`)
		case webuiLocal + skillsPath + "/":
			return response(`[{"id":"private","name":"SECRET","is_active":true,"description":"SECRET"},{"id":"` + shared + `","name":"共用 · 撰稿","is_active":true,"description":"文字","version_id":"a","content":"DO-NOT-PLAN"}]`)
		case webuiLocal + skillsPath + "/id/" + shared:
			return response(fmt.Sprintf(`{"id":%q,"name":"共用 · 撰稿","is_active":true,"version_id":%q,"content":"DO-NOT-PLAN"}`, shared, version))
		case ai + dispatchAPI, ai + uiBase + "/chat/completions":
			raw, _ := io.ReadAll(r.Body)
			if len(r.Header.Get("X-HHC-AI-Actor")) != 64 || bytes.Contains(raw, []byte(uid)) || bytes.Contains(raw, []byte("SECRET")) || bytes.Contains(raw, []byte(shared)) {
				t.Fatal("identity or private skill leaked")
			}
			if r.URL.Path == dispatchAPI {
				calls++
				if bytes.Contains(raw, []byte("DO-NOT-PLAN")) || bytes.Contains(raw, []byte("新增消息草稿")) != (role == "admin") {
					t.Fatal("menu not scoped")
				}
				if beforeReply != nil {
					beforeReply()
				}
				data, _ := json.Marshal(pick)
				return response(string(data))
			}
			answers++
			if !bytes.Contains(raw, []byte("DO-NOT-PLAN")) {
				t.Fatal("selected skill missing")
			}
			return response(`{"choices":[{"message":{"role":"assistant","content":"合成內容"}}]}`)
		default:
			t.Fatal("unexpected outbound call")
		}
		return nil, ErrUnavailable
	})}
	v := accessSession{access: "fixture", localToken: "native", user: uid + "@staff.invalid", role: role, expiry: time.Now().Add(time.Hour)}
	g := &accessGate{origin: uiOrigin, client: client, desk: &desk{client: client, ai: ai, token: "fixture", slots: make(chan struct{}, 1)}, nas: &nasWorkspace{ro: &nasRO{}}, sessions: map[string]accessSession{"a": v}}
	send := func(data, tab string, want int) dispatchResult {
		r := httptest.NewRequest("POST", "/hhc/dispatch", strings.NewReader(data))
		r.AddCookie(&http.Cookie{Name: sid, Value: "a"})
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("Content-Type", "application/json")
		if tab == "" {
			tab = tabID(r)
		}
		r.Header.Set("X-Document-Session", tab)
		w := httptest.NewRecorder()
		if tab != tabID(r) {
			g.workspace(w, r, v)
		} else {
			g.dispatch(w, r, v)
		}
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
		var result dispatchResult
		if want == 200 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid response")
		}
		return result
	}
	const request = `{"question":"幫我找週報"}`
	send(request, "wrong", 403)
	send(`{"question":"試","role":"admin"}`, "", 400)
	if calls != 0 {
		t.Fatal("invalid request billed")
	}
	if s := send(request, "", 200); s.Kind != "nas" || s.Query != "週報" {
		t.Fatal("nas")
	}
	pick.Query = "2026/12"
	if s := send(`{"question":"找 NAS 2026/12"}`, "", 200); s.Kind != "nas" || s.Query != "" {
		t.Fatal("invalid NAS path")
	}
	pick.Query = "unrequested"
	send(request, "", 422)
	pick = dispatchCall{Choice: 2}
	if s := send(request, "", 200); s.Kind != "skill" || s.Answer != "合成內容" || s.Skill != "共用 · 撰稿" {
		t.Fatal("no answer")
	}
	g.policySource = func(_ context.Context, s policySpec) (string, error) {
		if s.id == soulPolicyID {
			version = "b"
		}
		return s.initial, nil
	}
	send(request, "", 409)
	g.policySource = nil
	if answers != 1 {
		t.Fatal("stale version")
	}
	version = "a"
	pick = dispatchCall{Choice: 999}
	send(request, "", 502)
	pick = dispatchCall{}
	if s := send(request, "", 200); s.Kind != "none" {
		t.Fatal("uncertain")
	}
	t.Run("registered MCP", func(t *testing.T) {
		b := mcpBinding{ID: "first", Label: "檔名", Skill: shared, Endpoint: "https://example.invalid/mcp", Tool: "search", Role: "user", Token: strings.Repeat("x", 36), Choices: []map[string]string{{}}}
		reg := &mcpRegistry{read: func(string) ([]byte, error) { return json.Marshal([]mcpBinding{b}) }, links: fixtureStore(t)}
		g.mcp = reg
		defer func() { g.mcp = nil; beforeReply = nil }()
		pick = dispatchCall{Choice: 3, Query: "週報"}
		send(request, "", 502)
		activateFixture(t, reg)
		if result := send(request, "", 200); result.Kind != "mcp" || result.ID != "first" || result.Skill != "共用 · 撰稿" {
			t.Fatal("tool not bound")
		}
		beforeReply = func() { activateFixture(t, reg) }
		send(request, "", 409)
		beforeReply = nil
		b.Role = "admin"
		activateFixture(t, reg)
		send(request, "", 502)
	})
	role = "admin"
	v.role = role
	g.sessions["a"] = v
	pick = dispatchCall{Choice: 2}
	if s := send(request, "", 200); s.Kind != "admin" || s.ID != "news.create" {
		t.Fatal("admin selection")
	}
	beforeReply = func() { grant = false }
	send(request, "", 403)
}
