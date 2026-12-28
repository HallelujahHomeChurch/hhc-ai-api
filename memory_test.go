package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPersonalMemory(t *testing.T) {
	a := accessSession{user: "alice@staff.invalid", role: "user", localToken: "a", access: "a", expiry: time.Now().Add(time.Hour)}
	b := accessSession{user: "bob@staff.invalid", role: "admin", localToken: "b", access: "b", expiry: a.expiry}
	rows := map[string]string{}
	reads, writes := 0, 0
	g := &accessGate{desk: &desk{master: make([]byte, 32)}, origin: uiOrigin, sessions: map[string]accessSession{"a": a, "b": b}}
	g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		owner := r.Header.Get(trustedUser)
		if r.Header.Get(trustedRole) != "user" || r.Header.Get("Authorization") != "Bearer "+owner[:1] || r.Header.Get("Cookie") != "" {
			t.Error("identity")
		}
		switch r.Method + " " + r.URL.String() {
		case "GET " + webuiLocal + settingsPath + "?raw=true":
			reads++
		case "POST " + webuiLocal + settingsPath + "/update":
			writes++
			raw, _ := io.ReadAll(r.Body)
			var patch map[string]map[string]string
			if json.Unmarshal(raw, &patch) != nil || len(patch) != 1 || len(patch["ui"]) != 1 || patch["ui"][memoryKey] == "" || strings.Contains(string(raw), "私有") {
				t.Error("unsafe patch")
			}
			rows[owner] = string(raw)
		default:
			t.Error("route")
		}
		data := rows[owner]
		if data == "" {
			data = "null"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	req := func(v accessSession, s string) *http.Request {
		r := httptest.NewRequest("POST", "/hhc/memory", strings.NewReader(s))
		r.AddCookie(chatCookie(v.access))
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("X-Document-Session", tabID(r))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	panel := func(v accessSession, s string, code int) map[string]any {
		w := httptest.NewRecorder()
		g.workspace(w, req(v, s), v)
		if code != w.Code {
			t.Fatalf("want %d got %d", code, w.Code)
		}
		var out map[string]any
		if code == 200 && (json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out) != 7) {
			t.Fatal("unexpected view")
		}
		return out
	}
	const load = `{"action":"load"}`
	const save = `{"action":"save","version":"initial","enabled":true,"text":"私有 {{USER_NAME}}"}`
	r := req(a, "")
	if panel(a, load, 200)["enabled"] != false || g.personalize(r, a, savedID, "請用英文回答", true) != "" || writes != 0 {
		t.Fatal("default")
	}
	for _, s := range []string{`{"action":"load","user":"other"}`, `{"action":"save","enabled":true,"enabled":false,"text":"","version":"initial"}`, strings.Replace(save, "私有", strings.Repeat("人", 670), 1)} {
		panel(a, s, 400)
	}
	bad := req(a, save)
	bad.Header.Set("X-Document-Session", tabID(req(b, "")))
	w := httptest.NewRecorder()
	g.workspace(w, bad, a)
	if w.Code != 403 {
		t.Fatal("cross tab")
	}
	ch := make(chan int, 2)
	for range 2 {
		go func() { w := httptest.NewRecorder(); g.workspace(w, req(a, save), a); ch <- w.Code }()
	}
	x, y := <-ch, <-ch
	if x+y != 609 || writes != 1 {
		t.Fatal("lost update", x, y, writes)
	}
	if panel(b, load, 200)["text"] != "" {
		t.Fatal("admin bypass")
	}
	rows[b.user] = rows[a.user]
	panel(b, load, 503)
	delete(rows, b.user)
	readBefore := reads
	memory := func(id, text string) string { return g.personalize(r, a, id, text, true) }
	for _, prefix := range []string{"temporary:", "local:"} {
		temp := httptest.NewRequest("POST", "/", strings.NewReader(`{"chat_id":"`+prefix+`abc","model":"hhc-chat","messages":[{"role":"user","content":"請用英文回答"}]}`))
		if !filterChat(temp, defaultPolicy, nil, memory, nativeFeatures{memory: true}) || reads != readBefore {
			t.Fatal("temporary")
		}
	}
	run := func(id string) []byte {
		body := strings.Replace(fixtureTurn, "同工測試", "請用英文回答", 1)
		body = strings.Replace(body, "29589e4b-83eb-47c8-8fbc-bda81450e64a", id, 1)
		in := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if !filterChat(in, defaultPolicy, func(string) bool { return true }, memory, nativeFeatures{memory: true}) {
			t.Fatal("chat")
		}
		raw, _ := io.ReadAll(in.Body)
		if strings.Contains(string(raw), "私有") {
			t.Fatal("saved preference")
		}
		var f struct{ Messages []turn }
		if json.Unmarshal(raw, &f) != nil || !strings.HasPrefix(f.Messages[0].Content, ticketPrefix) {
			t.Fatal("missing reference")
		}
		raw, _ = json.Marshal(map[string]any{"messages": []turn{{"developer", f.Messages[0].Content}, {"user", "本次請用日文"}}})
		return raw
	}
	first := run(savedID)
	if _, ok := g.preferenceBody(first, b.user); ok {
		t.Fatal("cross-user")
	}
	unused := run(savedID)
	if panel(a, load, 200)["language"] != "" {
		t.Fatal("replayed observation")
	}
	payload := run("29589e4b-83eb-47c8-8fbc-bda81450e64a")
	raw, ok := g.preferenceBody(payload, a.user)
	var out struct{ Messages []turn }
	if !ok || json.Unmarshal(raw, &out) != nil || out.Messages[0].Role != "developer" || !strings.HasPrefix(out.Messages[0].Content, defaultPolicy+"\n個人記憶：") || out.Messages[1].Role != "user" || !strings.Contains(out.Messages[1].Content, "私有 {{USER_NAME}}") || !strings.Contains(out.Messages[1].Content, "英文") || !strings.HasSuffix(out.Messages[1].Content, "本次請用日文") {
		t.Fatal("preference priority")
	}
	if _, ok := g.preferenceBody(payload, a.user); ok {
		t.Fatal("replay")
	}
	var request struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(payload, &request) != nil {
		t.Fatal("native fixture")
	}
	request.Messages = append(request.Messages, json.RawMessage(`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"search","arguments":"{}"}}]}`), json.RawMessage(`{"role":"tool","tool_call_id":"call_1","content":"fixture result"}`))
	continuation, _ := json.Marshal(request)
	if result, ok := g.preferenceBody(continuation, a.user); !ok || !strings.Contains(string(result), `"tool_calls"`) || !strings.Contains(string(result), "英文") || strings.Contains(string(result), ticketPrefix) {
		t.Fatal("native continuation")
	}
	state := panel(a, load, 200)
	if state["language"] != "英文" {
		t.Fatal("not learned")
	}
	off := panel(a, fmt.Sprintf(`{"action":"save","enabled":false,"text":"私有","version":%q}`, state["version"]), 200)
	if _, ok := g.preferenceBody(unused, a.user); ok {
		t.Fatal("pending after disable")
	}
	if _, ok := g.preferenceBody(continuation, a.user); ok {
		t.Fatal("continuation after disable")
	}
	if off["language"] != "英文" || memory(savedID, "請用日文回答") != "" {
		t.Fatal("disabled")
	}
	state = panel(a, fmt.Sprintf(`{"action":"clear","version":%q}`, off["version"]), 200)
	if state["enabled"] != false || state["text"] != "" || state["language"] != "" {
		t.Fatal("not cleared")
	}
	panel(a, save, 409)
	delete(g.sessions, "a")
	panel(a, load, 403)
}
