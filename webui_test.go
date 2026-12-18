package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrivateWebUI(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	ledger := &fakeLedger{}
	s, e := configure(func(k string) string { return env[k] }, ledger)
	if e != nil {
		t.Fatal(e)
	}
	for _, tier := range chatTiers {
		rt := s.routes[tier.Key]
		if rt.slots != s.routes["webui"].slots || rt.token != s.routes["webui"].token {
			t.Fatal("separate admission")
		}
		if tier.Key != "webui" && invoke(s, tier.Key, rt.token, body).Code != 404 {
			t.Fatal("direct tier route")
		}
		rt.send = func(_ context.Context, p string, b []byte) (Result, error) {
			var req struct{ Model string }
			expected := tier.Primary
			if p == "azure" {
				expected = tier.Fallback
			}
			if json.Unmarshal(b, &req) != nil || req.Model != expected || !strings.Contains(string(b), `"store":false`) {
				t.Error("unsafe forwarding")
			}
			if p == "openai" {
				return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
			}
			return Result{Status: 200, Body: []byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`)}, nil
		}
		s.routes[tier.Key] = rt
	}
	send := func(path, caller, data string) *httptest.ResponseRecorder {
		method := "POST"
		if path == "/models" {
			method = "GET"
		}
		r := httptest.NewRequest(method, uiBase+path, strings.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+env["AI_"+caller+"_TOKEN"])
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	valid := `{"model":"hhc-chat","messages":[{"role":"user","content":"test"}],"stream":false}`
	if w := send("/models", "WEBUI", ""); w.Code != 200 || !strings.Contains(w.Body.String(), alias) {
		t.Fatal(w.Code)
	}
	if send("/models", "CMS", "").Code != 403 || send("/responses", "WEBUI", body).Code != 404 || send("/chat/completions", "ASSISTANT", valid).Code != 403 || invoke(s, "line", env["AI_WEBUI_TOKEN"], body).Code != 403 {
		t.Fatal("cross caller")
	}
	for _, bad := range []string{strings.Replace(valid, alias, "other", 1), strings.Replace(valid, `"stream"`, `"tools":[], "stream"`, 1), strings.Replace(valid, "user", "tool", 1)} {
		if send("/chat/completions", "WEBUI", bad).Code != 400 {
			t.Error("unsafe chat payload")
		}
	}
	if len(ledger.attempts) > 0 {
		t.Fatal("premature inference")
	}
	for _, tier := range chatTiers {
		ledger.attempts = nil
		selected := strings.Replace(valid, alias, tier.ID, 1)
		for _, flag := range []string{"true", "false"} {
			w := send("/chat/completions", "WEBUI", strings.Replace(selected, "false", flag, 1))
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"model":"`+tier.ID+`"`) || !strings.Contains(w.Body.String(), "synthetic") || strings.Contains(w.Body.String(), "[DONE]") != (flag == "true") {
				t.Fatal(w.Code)
			}
		}
		if strings.Join(ledger.attempts, ",") != "openai,azure,openai,azure" {
			t.Error(ledger.attempts)
		}

		ledger.deny = "openai"
		if send("/chat/completions", "WEBUI", selected).Code != 429 || len(ledger.attempts) != 4 {
			t.Fatal("local budget bypass")
		}
		ledger.deny = ""
	}
}

func TestLeadingDeveloperRewriteOnPrivateHopOnly(t *testing.T) {
	for _, tier := range chatTiers {
		for _, first := range []bool{true, false} {
			msgs := []map[string]string{{"role": "developer", "content": "synthetic"}, {"role": "user", "content": "question"}}
			if !first {
				msgs[0], msgs[1] = msgs[1], msgs[0]
			}
			raw, _ := json.Marshal(map[string]any{"model": tier.ID, "messages": msgs})
			b, _, _ := chatRequest(raw, 4096)
			if (b != nil) != (first && tier.ID != alias) || (b != nil && !strings.Contains(string(b), `"role":"system"`)) {
				t.Fatal(tier.ID, first)
			}
			raw, _ = json.Marshal(map[string]any{"model": tier.ID, "messages": msgs, "chat_id": "temporary:fixture"})
			if nativeChat(httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(string(raw)))) {
				t.Fatal("browser supplied developer")
			}
		}
	}
}
