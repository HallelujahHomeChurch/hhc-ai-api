package main

import (
	"context"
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
		for _, bad := range []*http.Request{req("personal", "system"), req("<$"+nasPolicyID+">", "user"), req("<$"+policyID+">", "user"), req("<$"+soulPolicyID+">", "user"), req("/NAS private", "user"), req("幫我找一下 NAS 文件", "user")} {
			if nativeChat(bad) {
				t.Fatal("untrusted command")
			}
		}
	}
	g := &accessGate{}
	for _, scope := range []string{"global", "nas", "soul"} {
		spec := g.rules(scope)
		if !reservedName(spec.name) || skillRequest(httptest.NewRequest("GET", skillsPath+"/id/"+spec.id, nil), true) {
			t.Fatal("private record")
		}
	}
}

func TestChatPolicyLimits(t *testing.T) {
	full := strings.Repeat("x", policyLimit)
	g := &accessGate{policySource: func(context.Context, policySpec) (string, error) { return full, nil }}
	p, err := g.chatText(t.Context(), "", "")
	r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(`{"model":"hhc-chat","messages":[{"role":"user","content":"hi"}],"chat_id":"temporary:test"}`))
	if err != nil || p != full+soulBoundary+full || !chatWithPolicy(r, p) {
		t.Fatal("valid combined policy rejected")
	}
	for _, scope := range []string{"global", "soul"} {
		if _, err := g.chatText(t.Context(), scope, full+"x"); err == nil {
			t.Fatal("oversized draft")
		}
	}
}

func TestGlobalRules(t *testing.T) {
	a := agentSetup(t, "ai:webui:use")
	g := a.g
	g.policySource = g.publishedText
	g.nas = &nasWorkspace{ro: &nasRO{guide: nasGuide{GlobalRules: "main-rule", NASRules: "nas-rule"}}}
	g.sessions["fixture"] = g.sessions["one"]
	identity := g.client.Transport
	writes := 0
	var nasSaved, soulSaved policyRecord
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
		case skillsPath + "/id/" + soulPolicyID:
			if soulSaved.Text == "" {
				status = 404
			} else {
				b, _ := json.Marshal(soulSaved)
				data = string(b)
			}
		case skillsPath + "/id/" + soulPolicyID + "/history":
			data = `[{"id":"soul-v1","created_at":42}]`
		case skillsPath + "/id/" + soulPolicyID + "/history/soul-v1":
			data = `{"snapshot":{"content":"warm"}}`
		case skillsPath + "/id/" + nasPolicyID:
			if nasSaved.Text == "" {
				status = 404
			} else {
				b, _ := json.Marshal(nasSaved)
				data = string(b)
			}
		case skillsPath + "/id/" + nasPolicyID + "/history":
			data = "[]"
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
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Active == nil || *body.Active || len(body.Grants) != 0 {
				t.Fatal("unsafe record")
			}
			if body.ID == soulPolicyID {
				if body.Name != soulPolicyName || len(body.Files) != 1 || body.Files[0].Path != "SKILL.md" || r.URL.Path != skillsPath+"/create" {
					t.Fatal("SOUL record isolation")
				}
				soulSaved = body.policyRecord
				soulSaved.Version, soulSaved.Text, soulSaved.Owner = "soul-v1", body.Files[0].Content, "internal"
				b, _ := json.Marshal(soulSaved)
				data = string(b)
				break
			}
			if body.ID == nasPolicyID {
				if body.Name != nasPolicyName || len(body.Files) != 1 || body.Files[0].Content != "reader only" || r.URL.Path != skillsPath+"/create" {
					t.Fatal("NAS record isolation")
				}
				nasSaved = body.policyRecord
				nasSaved.Version, nasSaved.Text, nasSaved.Owner = "nas-v1", body.Files[0].Content, "internal"
				b, _ := json.Marshal(nasSaved)
				data = string(b)
				break
			}
			if body.Expected != record.Version || body.ID != policyID {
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
	call(`{"action":"load","scope":"other"}`, 400)
	call(`{"action":"load","scope":null}`, 400)
	if !strings.Contains(call(`{"action":"load","scope":"nas"}`, 200), "nas-rule") {
		t.Fatal("incorrect NAS rules")
	}
	if !strings.Contains(call(load, 200), "main-rule") {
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
	call(`{"action":"publish","scope":"nas","text":"reader only","version":"initial","confirm":true}`, 200)
	if !strings.Contains(call(`{"action":"load","scope":"nas"}`, 200), "reader only") || !strings.Contains(call(load, 200), "second") {
		t.Fatal("policies crossed")
	}
	const soulLoad = `{"action":"load","scope":"soul"}`
	const soulPublish = `{"action":"publish","scope":"soul","text":"warm","version":"initial","confirm":true}`
	if !strings.Contains(call(soulLoad, 200), "Ezra（以斯拉）") {
		t.Fatal("missing initial persona")
	}
	if p, err := g.chatText(t.Context(), "", ""); err != nil || p != defaultSoul+soulBoundary+"second" {
		t.Fatal("chat missing default persona")
	}
	call(soulPublish, 200)
	call(soulPublish, 409)
	if !strings.Contains(call(soulLoad, 200), "soul-v1") ||
		!strings.Contains(call(`{"action":"history","scope":"soul","version":"soul-v1"}`, 200), "warm") ||
		!strings.Contains(call(`{"action":"history","scope":"soul","version":"initial"}`, 200), "Ezra") {
		t.Fatal("persona version history")
	}
	if p, err := g.chatText(t.Context(), "", ""); err != nil || p != "warm"+soulBoundary+"second" {
		t.Fatal("stale or misordered persona")
	}
	if p, err := g.globalText(t.Context()); err != nil || p != "second" {
		t.Fatal("persona leaked to machine instructions")
	}
	*soulSaved.Active = true
	call(soulLoad, 503)
	if _, err := g.chatText(t.Context(), "", ""); err == nil {
		t.Fatal("unsafe persona accepted")
	}
	*soulSaved.Active = false
	*record.Active = true
	call(load, 503)
	*record.Active = false
	wantDraft := "warm" + soulBoundary + "draft"
	g.desk = &desk{ai: "https://fixture.invalid", slots: make(chan struct{}, 1), client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		var body struct{ Messages []turn }
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 2 || body.Messages[0] != (turn{"system", wantDraft}) {
			t.Fatal("draft")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))}, nil
	})}}
	call(`{"action":"test","text":"draft","question":"hello","confirm":true}`, 200)
	wantDraft = "new persona" + soulBoundary + "second"
	call(`{"action":"test","scope":"soul","text":"new persona","question":"hello","confirm":true}`, 200)
	wantDraft = "warm" + soulBoundary + "second\nnew NAS rule\n" + nasAnswerRule
	call(`{"action":"test","scope":"nas","text":"new NAS rule","question":"hello","confirm":true}`, 200)
	if !strings.Contains(call(soulLoad, 200), "warm") {
		t.Fatal("preview changed published persona")
	}
	revoke = true
	call(`{"action":"publish","text":"third","version":"2","confirm":true}`, 403)
	staff := g.sessions["one"]
	staff.role = "user"
	g.sessions["fixture"] = staff
	call(load, 403)
	call(`{"action":"load","scope":"nas"}`, 403)
	call(publish, 403)
	call(soulLoad, 403)
	call(soulPublish, 403)
	call(`{"action":"test","scope":"soul","text":"fake","question":"hello","confirm":true}`, 403)
	if writes != 2 {
		t.Fatal("unauthorized publish")
	}
}
