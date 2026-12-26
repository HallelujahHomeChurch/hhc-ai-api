package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatPolicyBoundary(t *testing.T) {
	for _, tier := range chatTiers {
		req := func(content, role string) *http.Request {
			return httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q,"chat_id":"temporary:test","messages":[{"role":"system","content":%q},{"role":"user","content":"hello"}],"user_message":{"role":%q,"content":"hello"}}`, tier.ID, content, role)))
		}
		r := req("personal", "user")
		var body struct{ Messages []turn }
		if !chatWithPolicy(r, "published") || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 3 || body.Messages[0] != (turn{"system", "published"}) || body.Messages[1].Role != "user" {
			t.Fatal(tier.ID)
		}
		for _, bad := range []*http.Request{req("personal", "system"), req("<$"+policyID+">", "user"), req("/NAS private", "user"), req("幫我找一下 NAS 文件", "user")} {
			if nativeChat(bad) {
				t.Fatal("untrusted command")
			}
		}
	}
	if skillRequest(httptest.NewRequest("GET", skillsPath+policyPath, nil), true) {
		t.Fatal("private record")
	}
}

func TestGlobalRules(t *testing.T) {
	a := agentSetup(t, "ai:webui:use")
	g := a.g
	g.policySource = g.publishedText
	g.sessions["fixture"] = g.sessions["one"]
	identity := g.client.Transport
	writes := 0
	record := policyRecord{ID: policyID, Name: policyName, Owner: "internal", Active: new(bool), Grants: []json.RawMessage{}}
	revoke := false
	g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(trustedUser) != policyOwner {
			return identity.RoundTrip(r)
		}
		if r.Header.Get(trustedRole) != "user" || r.Header.Get("Cookie") != "" {
			t.Fatal("privileged owner")
		}
		status, data := 200, ""
		switch r.URL.Path {
		case "/api/v1/auths/signin", "/api/v1/auths/":
			data = fmt.Sprintf(`{"id":"internal","email":%q,"role":"user","token":"fixture"}`, policyOwner)
		case skillsPath + policyPath:
			if revoke {
				a.role = "user"
			}
			if writes == 0 {
				status = 404
			}
			b, _ := json.Marshal(record)
			data = string(b)
		case skillsPath + "/create", skillsPath + policyPath + "/update":
			var body struct {
				policyRecord
				Expected          string `json:"expected_version_id"`
				Files, Operations []struct{ Op, Path, Content string }
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Expected != record.Version || body.ID != policyID || body.Active == nil || *body.Active || len(body.Grants) != 0 {
				t.Fatal("unsafe publish")
			}
			files := append(body.Files, body.Operations...)
			if len(files) != 1 || files[0].Path != "SKILL.md" || writes > 0 && files[0].Op != "put" {
				t.Fatal("incorrect version update")
			}
			writes++
			record.Version, record.Text = fmt.Sprint(writes), files[0].Content
			b, _ := json.Marshal(record)
			data = string(b)
		case skillsPath + policyPath + "/history":
			data = `[{"id":"1","created_at":42}]`
		case skillsPath + policyPath + "/history/1":
			data = `{"snapshot":{"content":"first"}}`
		default:
			t.Fatal(r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	call := func(body string, code int) string {
		t.Helper()
		r := publishFixture(body)
		r.Host = "ai.alive.org.tw"
		r.URL.Path = "/hhc/policy"
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("got %d want %d", w.Code, code)
		}
		return w.Body.String()
	}
	const load = `{"action":"load"}`
	const publish = `{"action":"publish","text":"first","confirm":true,"version":"initial"}`
	if !strings.Contains(call(load, 200), "initial") {
		t.Fatal("no initial policy")
	}
	call(strings.Replace(publish, "true", "false", 1), 400)
	call(strings.Replace(publish, "confirm", "Confirm", 1), 400)
	call(publish, 200)
	call(publish, 409)
	if !strings.Contains(call(load, 200), "created_at") {
		t.Fatal("no history")
	}
	call(`{"action":"publish","text":"second","version":"1","confirm":true}`, 200)
	if !strings.Contains(call(`{"action":"history","version":"1"}`, 200), "first") {
		t.Fatal("history")
	}
	if p, e := g.globalText(t.Context()); e != nil || p != "second" {
		t.Fatal("stale policy")
	}
	*record.Active = true
	call(load, 503)
	*record.Active = false
	g.desk = &desk{ai: "https://fixture.invalid", slots: make(chan struct{}, 1), client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		var body struct{ Messages []turn }
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 2 || body.Messages[0] != (turn{"system", "draft"}) {
			t.Fatal("draft")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))}, nil
	})}}
	call(`{"action":"test","text":"draft","question":"hello","confirm":true}`, 200)
	revoke = true
	call(`{"action":"publish","text":"third","version":"2","confirm":true}`, 403)
	staff := g.sessions["one"]
	staff.role = "user"
	g.sessions["fixture"] = staff
	call(load, 403)
	call(publish, 403)
	if writes != 2 {
		t.Fatal("unauthorized publish")
	}
}
