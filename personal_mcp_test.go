package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPersonalMCPConfigurations(t *testing.T) {
	s := fixtureStore(t)
	ctx := t.Context()
	key, other := s.personalKey("alice"), s.personalKey("bob")
	a, err := s.personalLoad(ctx, s.db, key, false)
	if err != nil || a.revision != "0" || len(a.Servers) != 0 {
		t.Fatal("empty record")
	}
	b := a
	a.Servers = append(a.Servers, personalServer{ID: "a", Name: "example", URL: "https://example.com/mcp", Auth: "bearer", Secret: "fixture-private-secret"})
	if !s.personalSave(ctx, key, a) || s.personalSave(ctx, key, b) {
		t.Fatal("initial compare and swap")
	}
	a, err = s.personalLoad(ctx, s.db, key, false)
	if err != nil || a.find("a") == nil || a.find("a").Secret != "fixture-private-secret" || bytes.Contains(a.sealed, []byte("fixture-private-secret")) {
		t.Fatal("encrypted persistence")
	}
	if b, err = s.personalLoad(ctx, s.db, other, false); err != nil || len(b.Servers) != 0 {
		t.Fatal("another owner")
	}
	if _, err = s.box.Open(nil, nil, a.sealed, append([]byte(a.revision), other...)); err == nil {
		t.Fatal("substituted row")
	}
	w := httptest.NewRecorder()
	a.render(w)
	if bytes.Contains(w.Body.Bytes(), []byte("fixture-private-secret")) {
		t.Fatal("secret serialized")
	}
	b = a
	a.Servers = []personalServer{}
	if !s.personalSave(ctx, key, a) || s.personalSave(ctx, key, b) {
		t.Fatal("removed configuration restored")
	}
	if a, err = s.personalLoad(ctx, s.db, key, false); err != nil || len(a.Servers) != 0 {
		t.Fatal("removal failed")
	}
}

func TestPersonalMCPPanelAndDispatch(t *testing.T) {
	s := fixtureStore(t)
	const uid = "22222222-2222-4222-8222-222222222222"
	const ai = "https://model.invalid"
	v := accessSession{user: uid + "@staff.invalid", access: "fixture", localToken: "native", role: "user", links: &personalLinks{}, expiry: time.Now().Add(time.Hour)}
	personal := false
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		response := func(raw string) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
		}
		switch r.URL.String() {
		case accountBase + "/me":
			return response(fmt.Sprintf(`{"id":%q,"is_active":true,"is_email_verified":true,"roles":["user"],"permissions":["ai:webui:use"]}`, uid))
		case webuiLocal + "/api/v1/auths/":
			return response(fmt.Sprintf(`{"id":"local","email":%q,"role":"user"}`, v.user))
		case webuiLocal + skillsPath + "/":
			return response("[]")
		case ai + dispatchAPI:
			raw, _ := io.ReadAll(r.Body)
			personal = bytes.Contains(raw, []byte("private tool"))
			if bytes.Contains(raw, []byte("private-token")) || bytes.Contains(raw, []byte("example.com")) || bytes.Contains(raw, []byte(uid)) {
				t.Error("planner received private credential")
			}
			return response(`{"choice":1,"query":""}`)
		case ai + uiBase + "/chat/completions":
			return response(`{"choices":[{"message":{"role":"assistant","content":"{\"query\":\"fixture\"}"}}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		return nil, ErrUnavailable
	})}
	g := &accessGate{origin: uiOrigin, client: client, desk: &desk{client: client, ai: ai, token: "fixture", slots: make(chan struct{}, 1)}, mcp: &mcpRegistry{links: s, read: func(string) ([]byte, error) { return []byte("[]"), nil }}, sessions: map[string]accessSession{"a": v}}
	send := func(path, body string, want int) []byte {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sid, Value: "a"})
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Document-Session", tabID(r))
		w := httptest.NewRecorder()
		g.workspace(w, r, v)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
		return w.Body.Bytes()
	}
	raw := send(personalMCPPath, `{"action":"add","name":"private tool","url":"https://example.com/mcp","auth":"bearer","secret":"private-token","clientId":"","clientSecret":"","scope":"","revision":"0"}`, 200)
	if bytes.Contains(raw, []byte("private-token")) {
		t.Fatal("secret returned")
	}
	key := s.personalKey(v.user)
	p, e := s.personalLoad(t.Context(), s.db, key, false)
	if e != nil || len(p.Servers) != 1 {
		t.Fatal("fixture")
	}
	server := p.Servers[0].ID
	p.Servers[0].Tools = []personalTool{{Name: "find", Description: "Example", Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`), ReadOnly: true}}
	if !s.personalSave(t.Context(), key, p) {
		t.Fatal("fixture tools")
	}
	p, e = s.personalLoad(t.Context(), s.db, key, false)
	if e != nil {
		t.Fatal("reload")
	}
	raw = send("/hhc/dispatch", `{"question":"找 fixture"}`, 200)
	var got dispatchResult
	if json.Unmarshal(raw, &got) != nil || !personal || got.Kind != "personal_mcp" || got.ID != server || got.Tool != "find" || string(got.Arguments) != `{"query":"fixture"}` {
		t.Fatalf("dispatch result %s", raw)
	}
	raw = send(personalMCPPath, fmt.Sprintf(`{"action":"preview","id":%q,"revision":%q,"tool":"find","arguments":{"query":"fixture"}}`, server, p.revision), 200)
	var preview struct{ Ticket string }
	if json.Unmarshal(raw, &preview) != nil || preview.Ticket == "" {
		t.Fatal("no confirmation ticket")
	}
	send(personalMCPPath, fmt.Sprintf(`{"action":"remove","id":%q,"revision":%q}`, server, p.revision), 200)
	send(personalMCPPath, fmt.Sprintf(`{"action":"confirm","id":%q,"revision":%q,"tool":"find","arguments":{"query":"fixture"},"ticket":%q}`, server, p.revision, preview.Ticket), 409)
}

func TestPersonalMCPInput(t *testing.T) {
	valid := []byte(`{"action":"add","name":"MCP","url":"https://example.com/mcp","auth":"bearer","secret":"fixture","clientId":"","clientSecret":"","scope":"","revision":"0"}`)
	var data map[string]json.RawMessage
	if !personalDecode(valid, nil, &data) {
		t.Fatal("valid input")
	}
	if _, ok := personalServerFrom(data); !ok {
		t.Fatal("valid server")
	}
	data["url"] = json.RawMessage(`"https://127.0.0.1/mcp"`)
	if _, ok := personalServerFrom(data); ok {
		t.Fatal("loopback")
	}
	if personalDecode([]byte(`{"action":"add","action":"remove"}`), nil, &data) {
		t.Fatal("duplicate fields")
	}
}
