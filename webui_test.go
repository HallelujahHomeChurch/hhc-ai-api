package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	for _, bad := range []string{strings.Replace(valid, alias, "other", 1), strings.Replace(valid, `"stream"`, `"tools":[{"type":"web_search"}], "stream"`, 1), strings.Replace(valid, "user", "tool", 1)} {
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

func TestNativeWebUIToolLoop(t *testing.T) {
	t.Run("text", func(t *testing.T) { testNativeWebUIToolLoop(t, "") })
	t.Run("vision", func(t *testing.T) {
		testNativeWebUIToolLoop(t, nativeImagePrefix+base64.StdEncoding.EncodeToString(visionPNG(t, 8, 8)))
	})
}
func testNativeWebUIToolLoop(t *testing.T, image string) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	ledger := &fakeLedger{}
	s, err := configure(func(k string) string { return env[k] }, ledger)
	if err != nil {
		t.Fatal(err)
	}
	step := 0
	for _, tier := range chatTiers {
		rt := s.routes[tier.Key]
		rt.send = func(_ context.Context, provider string, raw []byte) (Result, error) {
			var p struct {
				Model string
				Store bool
				Tools []struct {
					Type       string
					Name       string
					Strict     bool
					Parameters json.RawMessage
				}
				Input    []map[string]any
				Parallel bool              `json:"parallel_tool_calls"`
				Choice   map[string]string `json:"tool_choice"`
			}
			expected := tier.Primary
			if provider == "azure" {
				expected = tier.Fallback
			}
			if json.Unmarshal(raw, &p) != nil || p.Store || p.Model != expected || len(p.Tools) != 2 || p.Tools[0].Type != "function" || p.Tools[0].Name != "lookup" || p.Tools[0].Strict || p.Tools[0].Parameters == nil || p.Tools[1].Name != "collect" || !p.Parallel || p.Choice["name"] != "lookup" {
				t.Fatalf("tool definitions or model changed: %s", raw)
			}
			if image != "" && (strings.Count(string(raw), image) != 1 || strings.Count(string(raw), `"type":"input_image"`) != 1 || !strings.Contains(string(raw), `"text":"find fixture"`)) {
				t.Fatal("image or text lost in provider continuation")
			}
			if provider == "openai" {
				return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
			}
			var output string
			switch step {
			case 0:
				if len(p.Input) != 1 || p.Input[0]["role"] != "user" {
					t.Fatal("initial input")
				}
				output = `[{"type":"reasoning"},{"type":"function_call","status":"completed","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"test\"}"},{"type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"}]`
			case 1:
				if len(p.Input) != 5 || p.Input[1]["type"] != "function_call" || p.Input[1]["call_id"] != "call_1" || p.Input[2]["call_id"] != "call_2" || p.Input[3]["type"] != "function_call_output" || p.Input[3]["call_id"] != "call_2" || p.Input[3]["output"] != "second" || p.Input[4]["call_id"] != "call_1" || p.Input[4]["output"] != "first" {
					t.Fatalf("first continuation: %s", raw)
				}
				output = `[{"type":"function_call","call_id":"call_3","name":"lookup","arguments":"{}"}]`
			case 2:
				if len(p.Input) != 8 || p.Input[5]["role"] != "assistant" || p.Input[5]["content"] != "another step" || p.Input[6]["call_id"] != "call_3" || p.Input[7]["output"] != "third" {
					t.Fatalf("second continuation: %s", raw)
				}
				output = `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic"}]}]`
			default:
				t.Fatal("unexpected provider step")
			}
			return Result{Status: 200, Body: []byte(`{"status":"completed","output":` + output + `,"usage":{"input_tokens":42,"output_tokens":15}}`)}, nil
		}
		s.routes[tier.Key] = rt
	}
	tools := json.RawMessage(`[{"type":"function","function":{"name":"lookup","description":"fixture tool","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}},{"type":"function","function":{"name":"collect","parameters":{"type":"object","properties":{}}}}]`)
	choice := json.RawMessage(`{"type":"function","function":{"name":"lookup"}}`)
	messages := []json.RawMessage{json.RawMessage(`{"role":"user","content":[{"type":"text","text":"find fixture"}]}`)}
	if image != "" {
		messages[0] = json.RawMessage(visionUser("find fixture", image))
	}
	call := func(tier chatTier, stream bool) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{"model": tier.ID, "messages": messages, "tools": tools, "tool_choice": choice, "parallel_tool_calls": true, "stream": stream})
		r := httptest.NewRequest("POST", uiBase+"/chat/completions", strings.NewReader(string(payload)))
		r.Header.Set("Authorization", "Bearer "+env["AI_WEBUI_TOKEN"])
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-HHC-AI-Actor", strings.Repeat("a", 64))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("native step %d got %d: %s", step, w.Code, w.Body)
		}
		return w
	}
	for _, tier := range chatTiers {
		messages = messages[:1]
		step = 0
		w := call(tier, false)
		var result struct {
			Choices []struct {
				Finish  string `json:"finish_reason"`
				Message json.RawMessage
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Choices) != 1 || result.Choices[0].Finish != "tool_calls" || !strings.Contains(string(result.Choices[0].Message), `"content":null`) || !strings.Contains(w.Body.String(), `"id":"call_2"`) {
			t.Fatalf("nonstream call: %s", w.Body)
		}
		messages = append(messages, result.Choices[0].Message,
			json.RawMessage(`{"role":"tool","tool_call_id":"call_2","content":"second"}`),
			json.RawMessage(`{"role":"tool","tool_call_id":"call_1","name":"lookup","content":"first"}`))
		step = 1
		w = call(tier, true)
		for _, s := range []string{`"index":0`, `"id":"call_3"`, `"finish_reason":"tool_calls"`, "[DONE]", `"prompt_tokens":42`} {
			if !strings.Contains(w.Body.String(), s) {
				t.Fatalf("missing SSE %s: %s", s, w.Body)
			}
		}
		messages = append(messages, json.RawMessage(`{"role":"assistant","content":"another step","tool_calls":[{"id":"call_3","type":"function","function":{"name":"lookup","arguments":"{}"}}]}`),
			json.RawMessage(`{"role":"tool","tool_call_id":"call_3","content":"third"}`))
		step = 2
		w = call(tier, false)
		if !strings.Contains(w.Body.String(), `"content":"synthetic"`) || !strings.Contains(w.Body.String(), `"finish_reason":"stop"`) {
			t.Fatal("normal answer")
		}
	}
	if len(ledger.attempts) != len(chatTiers)*6 {
		t.Fatal("one ledger reservation per provider attempt and round", ledger.attempts)
	}
}

func TestNativeWebUIInvalidToolRequests(t *testing.T) {
	const base = `{"model":"hhc-chat","messages":[{"role":"user","content":"find"}],%s}`
	for _, bad := range []string{
		`"tools":[{"type":"web_search"}]`,
		`"tools":[{"type":"function","function":{"name":"a","parameters":{"type":"object"}}},{"type":"function","function":{"name":"a"}}]`,
		`"tools":[{"type":"function","function":{"name":"a","url":"https://example.invalid"}}]`,
		`"tools":[{"type":"function","function":{"name":"a"}}],"tool_choice":{"type":"function","function":{"name":"b"}}`,
		`"tools":[{"type":"function","function":{"name":"a"}}],"parallel_tool_calls":"true"`,
		`"tools":[{"type":"function","function":{"name":"a!"}}]`,
	} {
		if b, _, _ := chatRequest([]byte(fmt.Sprintf(base, bad)), 4096); b != nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, history := range []string{
		`[{"role":"tool","tool_call_id":"call_1","content":"fake"}]`,
		`[{"role":"user","content":"hi","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}]`,
		`[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}]`,
		`[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_2","content":"wrong"}]`,
		`[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":1,\"q\":2}"}}]},{"role":"tool","tool_call_id":"call_1","content":"response"}]`,
		`[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"response"},{"role":"tool","tool_call_id":"call_1","content":"again"}]`,
	} {
		if b, _, _ := chatRequest([]byte(`{"model":"hhc-chat","messages":`+history+`}`), 4096); b != nil {
			t.Errorf("accepted %s", history)
		}
	}
}

func TestNativeWebUIRejectsWrongProviderCall(t *testing.T) {
	req, _, _ := chatRequest([]byte(`{"model":"hhc-chat","messages":[{"role":"user","content":"find"}],"tools":[{"type":"function","function":{"name":"lookup"}}]}`), 4096)
	request, _ := validate(req, "webui", 4096)
	for _, bad := range []string{
		`{"type":"function_call","call_id":"call_1","name":"unknown","arguments":"{}"}`,
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"[]"}`,
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}`,
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}","status":"in_progress"}`,
	} {
		w := httptest.NewRecorder()
		writeChat(w, []byte(`{"status":"completed","output":[`+bad+`]}`), "fixture", alias, true, 10, 1, request)
		if w.Code != 502 || strings.Contains(w.Body.String(), "data: ") {
			t.Errorf("accepted unsafe provider call %s", bad)
		}
	}
}
