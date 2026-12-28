package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestBootstrapReadGrant(t *testing.T) {
	var roles []string
	g := accessGate{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		role := r.Header.Get(trustedRole)
		roles = append(roles, role)
		if r.Header.Get(trustedUser) != "model-owner@staff.invalid" {
			t.Fatal("unexpected owner")
		}
		reply := fmt.Sprintf(`{"role":%q,"email":"model-owner@staff.invalid","token":"fixture"}`, role)
		if r.URL.Path == "/api/v1/models/model/access/update" {
			b, _ := io.ReadAll(r.Body)
			reply = string(b)
			if r.Header.Get("Authorization") != "Bearer fixture" || strings.Contains(reply, "write") {
				t.Fatal("wrong grant")
			}
		} else if r.URL.Path != "/api/v1/auths/signin" {
			t.Fatal("wrong route")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})}}
	if !g.seedChat(t.Context()) || !g.seedChat(t.Context()) || strings.Join(roles, ",") != strings.Repeat("admin,", len(chatTiers)+1)+"user" {
		t.Fatal(roles)
	}
	if !blockedManagement("POST", "/api/v1/models/model/access/update") {
		t.Fatal("client model administration")
	}
}
func TestNativeTemporaryContract(t *testing.T) {
	for _, tc := range []struct {
		extra string
		ok    bool
	}{
		{`"tool_ids":[],"params":{"function_calling":"native"},"features":{"web_search":true}`, true},
		{`"files":[{"id":"file"}]`, false}, {`"tool_ids":["terminal"]`, false}, {`"machine_id":"remote"`, false}, {`"message_ids":[{"model_id":"other"}]`, false},
	} {
		r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(`{"chat_id":"temporary:abc","model":"hhc-chat","messages":[{"role":"user","content":"ok"}],`+tc.extra+"}"))
		if nativeChat(r) != tc.ok {
			t.Fatal(tc)
		}
		if tc.ok {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "web_search") || !strings.Contains(string(b), `"native"`) {
				t.Fatal("unbounded chat")
			}
		}
	}
}
func TestPollAccountIsolation(t *testing.T) {
	g := &accessGate{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) { return nil, ErrUnavailable })}}
	v := accessSession{localToken: "current"}
	req := func(owner, packet string) *http.Request {
		r := httptest.NewRequest("POST", pollingPath+"?EIO=4&transport=polling&sid=engine_abc", strings.NewReader(packet))
		r.AddCookie(&http.Cookie{Name: sid, Value: owner})
		return r
	}
	res := &http.Response{Body: io.NopCloser(strings.NewReader(`0{"sid":"engine_abc"}`))}
	if g.polls.register(res, tabID(req("one", ""))) != nil {
		t.Fatal("handshake")
	}
	for _, m := range []string{`40{"token":"current"}`, "3", `42["user-join",{"auth":{"token":"current"}}]`, `42["heartbeat",{}]`, `420["session:refresh","22222222-2222-4222-8222-222222222222"]`, `4307[{"action":"accept","content":{"approve":true}}]`, `4308[{"action":"decline"}]`} {
		if !g.polling(req("one", m), v) || g.polling(req("two", m), v) {
			t.Fatal(m)
		}
	}
	for _, m := range []string{`40{"token":"stale"}`, `42["user-join",{"auth":{"token":"stale"}}]`, `42["other",{}]`, `420["session:refresh","bad"]`, `420["other","22222222-2222-4222-8222-222222222222"]`, `4307[{"action":"accept","content":{"approve":true,"extra":"command"}}]`, "3\x1e40{", `40/nsp,{}`} {
		if g.polling(req("one", m), v) {
			t.Fatalf("untrusted frame %s", m)
		}
	}
}
func TestAdminCSRFPair(t *testing.T) {
	for _, cookie := range []string{"matching", "stale"} {
		client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != adminAPI+"/account/v1/csrf-token" || len(r.Cookies()) != 0 || r.Header.Get("Authorization") != "" {
				t.Fatal("credential transfer")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"__csrf_token=" + cookie + "; Secure; Path=/"}}, Body: io.NopCloser(strings.NewReader(`{"csrf_token":"matching"}`))}, nil
		})}
		r := httptest.NewRequest("POST", "/", nil)
		if roleCSRF(client, r) != (cookie == "matching") {
			t.Fatal(cookie)
		}
		if cookie == "matching" && (r.Header.Get("Cookie") != "__csrf_token=matching" || r.Header.Get("X-CSRF-Token") != "matching") {
			t.Fatal("missing pair")
		}
	}
}
func TestClientScopes(t *testing.T) {
	raw, e := os.ReadFile("infra/webui-scopes.txt")
	if e != nil {
		t.Fatal(e)
	}
	needed := map[string]bool{"openid": true, "profile": true, "ai:webui:admin": true}
	for _, tool := range agentTools {
		for _, s := range strings.Fields(tool.permissions) {
			k, _, _ := strings.Cut(s, "|")
			if k != "admin" && k != "*" {
				needed[k] = true
			}
		}
	}
	for _, scope := range strings.Fields(string(raw)) {
		if !needed[scope] {
			t.Errorf("extra scope %s", scope)
		}
		delete(needed, scope)
	}
	if len(needed) > 0 {
		b, _ := json.Marshal(needed)
		t.Errorf("missing %s", b)
	}
}
func TestNativeSecondTurnAndAlternateEntry(t *testing.T) {
	const raw = `{"model":"hhc-chat","chat_id":"temporary:fixture","messages":[{"role":"user","content":"one"},{"role":"assistant","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello "},{"type":"output_text","text":"world"}]}]},{"role":"user","content":"two"}]}`
	r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(raw))
	if !nativeChat(r) {
		t.Fatal("second turn rejected")
	}
	b, _ := io.ReadAll(r.Body)
	if !strings.Contains(string(b), "hello world") || strings.Contains(string(b), "output_text") {
		t.Fatal("wrong history")
	}
	for _, k := range []string{"function_call", "image_url"} {
		if nativeChat(httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(strings.Replace(raw, "output_text", k, 1)))) {
			t.Fatal(k)
		}
	}
	for _, p := range []string{"/api/v1/chats/new", "/api/v1/chats/import", "/api/message", "/api/v1/messages", "/api/embeddings", "/api/v1/users/user/settings/update", "/api/v1/chat/completions/", "/api/chat/actions/exec"} {
		if !blockedManagement("POST", p) {
			t.Fatal(p)
		}
	}
}

func TestTiersOnlyRelabelGrantedModels(t *testing.T) {
	r := httptest.NewRecorder()
	r.WriteString(`{"data":[{"id":"gpt-6.3-astra"},{"id":"private"},{"id":"hhc-chat","name":"hhc-chat","meta":true}]}`)
	resp := r.Result()
	if labelModels(resp) != nil {
		t.Fatal("catalog")
	}
	b, _ := io.ReadAll(resp.Body)
	if string(b) != `{"data":[{"id":"hhc-chat","meta":true,"name":"GPT-6 Luna · 便宜"},{"id":"gpt-6.3-astra","name":"GPT-6.3 Astra · 高價"}]}` {
		t.Fatal(string(b))
	}
	for _, tier := range chatTiers {
		for _, id := range []string{tier.ID, "other"} {
			req := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q,"chat_id":"temporary:abc","message_ids":[{"model_id":%q,"message_id":"1"}],"messages":[{"role":"user","content":"test"}]}`, tier.ID, id)))
			if nativeChat(req) != (id == tier.ID) {
				t.Fatal(tier.ID, id)
			}
		}
	}
}

func TestNativeIntegratedChatAdmission(t *testing.T) {
	const temporary = `{"chat_id":"temporary:abc","model":"hhc-chat","messages":[{"role":"user","content":"幫我找一下 NAS 週報"}]`
	saved := strings.TrimSuffix(fixtureTurn, "}")
	for _, tc := range []struct {
		body                     string
		enabled                  nativeFeatures
		ok, tool, memory, search bool
	}{
		{temporary + `,"tool_ids":["server:mcp:hhc"],"features":{"memory":true}}`, nativeFeatures{tools: true, memory: true}, true, true, false, false},
		{saved + `,"features":{"memory":true,"web_search":true}}`, nativeFeatures{tools: true, memory: true}, true, true, true, false},
		{saved + `,"features":{"memory":true,"web_search":true,"code_interpreter":true}}`, nativeFeatures{tools: true, memory: true, webSearch: true}, true, true, true, true},
		{temporary + `,"features":{"memory":true,"web_search":true}}`, nativeFeatures{tools: true, memory: true, webSearch: true}, true, true, false, true},
		{saved + `,"features":{"memory":true,"web_search":true}}`, nativeFeatures{tools: true, webSearch: true}, true, true, false, true},
		{saved + `,"features":{"web_search":false}}`, nativeFeatures{tools: true, memory: true, webSearch: true}, true, true, true, false},
		{saved + `,"features":{"memory":true}}`, nativeFeatures{tools: true}, true, true, false, false},
		{fixtureTurn, nativeFeatures{tools: true, memory: true}, true, true, true, false},
		{saved + `,"features":{"memory":false}}`, nativeFeatures{tools: true, memory: true}, true, true, true, false},
		{temporary + `,"tool_ids":["server:mcp:other"]}`, nativeFeatures{tools: true, memory: true}, false, false, false, false},
		{temporary + `,"tool_ids":["server:mcp:hhc","server:mcp:hhc"]}`, nativeFeatures{tools: true, memory: true}, false, false, false, false},
		{temporary + `,"tools":[{"type":"function"}]}`, nativeFeatures{tools: true, memory: true}, false, false, false, false},
	} {
		r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(tc.body))
		calls := 0
		if got := filterChat(r, defaultPolicy, func(string) bool { return true }, func(string, string) string { calls++; return "" }, tc.enabled); got != tc.ok {
			t.Fatal("native feature admission", tc.body)
		}
		if tc.ok {
			if (calls == 1) != tc.memory {
				t.Fatal("legacy preference access")
			}
			var out map[string]json.RawMessage
			if json.NewDecoder(r.Body).Decode(&out) != nil || (string(out["tool_ids"]) == `["server:mcp:hhc"]`) != tc.tool ||
				string(out["params"]) != `{"function_calling":"native"}` {
				t.Fatal("native feature projection")
			}
			var features map[string]bool
			if raw := out["features"]; len(raw) != 0 && json.Unmarshal(raw, &features) != nil {
				t.Fatal("native features")
			}
			if features["memory"] != tc.memory || features["web_search"] != tc.search || features["code_interpreter"] ||
				strings.Contains(string(out["messages"]), "個人記憶：") != tc.memory ||
				strings.Contains(string(out["messages"]), "公開網路搜尋：") != tc.search {
				t.Fatal("native feature isolation")
			}
		}
	}
}
