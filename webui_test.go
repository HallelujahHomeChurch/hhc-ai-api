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
	var plans map[string]policy
	json.Unmarshal([]byte(env["AI_ROUTES_JSON"]), &plans)
	plans["webui"] = plans["summary"]
	b, _ := json.Marshal(plans)
	env["AI_ROUTES_JSON"] = string(b)
	ledger := &fakeLedger{}
	s, e := configure(func(k string) string { return env[k] }, ledger)
	if e != nil {
		t.Fatal(e)
	}
	rt := s.routes["webui"]
	rt.send = func(_ context.Context, p string, b []byte) (Result, error) {
		if strings.Contains(string(b), "hhc-chat") || !strings.Contains(string(b), `"store":false`) {
			t.Error("unsafe forwarding")
		}
		if p == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
		}
		return Result{Status: 200, Body: []byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`)}, nil
	}
	s.routes["webui"] = rt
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
	for _, flag := range []string{"true", "false"} {
		w := send("/chat/completions", "WEBUI", strings.Replace(valid, "false", flag, 1))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "synthetic") || strings.Contains(w.Body.String(), "[DONE]") != (flag == "true") {
			t.Fatal(w.Code)
		}
	}
	if strings.Join(ledger.attempts, ",") != "openai,azure,openai,azure" {
		t.Error(ledger.attempts)
	}
}
