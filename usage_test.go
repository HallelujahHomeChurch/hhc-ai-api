package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const usageChatBody = `{"model":"hhc-chat","messages":[{"role":"user","content":"synthetic"}]}`

func TestUsageBoundary(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	l := &fakeLedger{}
	s, err := configure(func(k string) string { return env[k] }, l)
	if err != nil {
		t.Fatal(err)
	}
	for key, rt := range s.routes {
		rt.send = func(context.Context, string, []byte) (Result, error) {
			t.Fatal("unauthorized inference")
			return Result{}, nil
		}
		s.routes[key] = rt
	}
	actor := strings.Repeat("a", 64)
	for _, tc := range []struct {
		method, path, caller, body string
		actors                     []string
		want                       int
	}{
		{"GET", "webui/usage", "CMS", "", nil, 403},
		{"GET", "webui/usage", "ASSISTANT", "", nil, 403},
		{"GET", "webui/usage", "LINE", "", nil, 403},
		{"GET", "webui/usage", "WEBUI", "", nil, 503}, // no reporting database
		{"GET", "webui/usage?", "WEBUI", "", nil, 404},
		{"GET", "webui/usage?actor=x", "WEBUI", "", nil, 404},
		{"GET", "webui/%75sage", "WEBUI", "", nil, 404},
		{"POST", "webui/usage", "WEBUI", "", nil, 404},
		{"GET", "webui/usage", "WEBUI", "unexpected", nil, 400},
		{"GET", "webui/usage", "WEBUI", "", []string{actor}, 400},
		{"POST", "translation/responses", "CMS", body, []string{actor}, 400},
		{"POST", "webui/chat/completions", "WEBUI", usageChatBody, []string{actor, actor}, 400},
		{"POST", "webui/chat/completions", "WEBUI", usageChatBody, []string{strings.ToUpper(actor)}, 400},
		{"POST", "webui/chat/completions", "WEBUI", usageChatBody, []string{"name@example.invalid"}, 400},
	} {
		r := httptest.NewRequest(tc.method, "/priv/v1/"+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+env["AI_"+tc.caller+"_TOKEN"])
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-ID", uuid.NewString())
		for _, v := range tc.actors {
			r.Header.Add("X-HHC-AI-Actor", v)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.want || len(l.attempts) != 0 {
			t.Fatalf("%s %s %s: %d", tc.method, tc.path, tc.caller, w.Code)
		}
	}
}

func TestMonthlyUsage(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	env["AI_BUDGET_JSON"] = `{"total":120000000,"workloads":{"line":{"cap":20000000,"openai":5000000}}}`
	s, err := configure(func(k string) string { return env[k] }, db)
	if err != nil {
		t.Fatal(err)
	}
	query := func() usageReport {
		t.Helper()
		r := httptest.NewRequest("GET", uiBase+"/usage", nil)
		r.Header.Set("Authorization", "Bearer "+env["AI_WEBUI_TOKEN"])
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var v usageReport
		if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" ||
			json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Rows == nil || strings.Contains(w.Body.String(), "synthetic") {
			t.Fatal("bad report", w.Code)
		}
		return v
	}
	v := query()
	var month string
	if db.QueryRow("select to_char(now() at time zone 'Asia/Taipei','YYYY-MM')").Scan(&month) != nil ||
		v.Month != month || v.Caps["openai"] != 100000000 || v.Total != 120000000 ||
		v.Workloads["line"]["openai"] != 5000000 || len(v.Rows) != 0 {
		t.Fatal("empty month or policy")
	}
	// Simulate historical data and an idempotent rolling migration.
	if _, err := db.Exec(`alter table ai_attempt drop column actor;
 insert into ai_budget(period,provider)
 values(date_trunc('month',now() at time zone 'Asia/Taipei')::date - interval '1 month','openai'),
       (date_trunc('month',now() at time zone 'Asia/Taipei')::date,'openai');
 insert into ai_attempt(request_id,provider,period,workload,model,reserved,state)
 select gen_random_uuid(),provider,period,'line','historic',10,'rejected' from ai_budget;` + schema + schema); err != nil {
		t.Fatal(err)
	}
	rt := s.routes["webui"]
	rt.send = func(_ context.Context, p string, data []byte) (Result, error) {
		if strings.Contains(string(data), strings.Repeat("a", 64)) {
			t.Fatal("actor sent upstream")
		}
		if p == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
		}
		return Result{Status: 200, Body: []byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"synthetic"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`)}, nil
	}
	s.routes["webui"] = rt
	one, two := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, actor := range []string{one, one, two, ""} {
		r := httptest.NewRequest("POST", uiBase+"/chat/completions", strings.NewReader(usageChatBody))
		r.Header.Set("Authorization", "Bearer "+env["AI_WEBUI_TOKEN"])
		r.Header.Set("Content-Type", "application/json")
		if actor != "" {
			r.Header.Set("X-HHC-AI-Actor", actor)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	for _, state := range []string{"unknown", "pending"} {
		a := budgetAttempt("openai", "translation", 15)
		if err := db.reserve(ctx, a); err != nil {
			t.Fatal(err)
		}
		if state == "unknown" {
			if err := db.finish(ctx, a, state, 0, 0, 0, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	v = query()
	if len(v.Rows) != 9 {
		t.Fatal("row count", len(v.Rows))
	}
	for _, row := range v.Rows {
		switch row.Workload {
		case "webui":
			n := map[string]int64{one: 2, two: 1, "": 1}[row.Actor]
			if row.Attempts != n || row.Held != 0 ||
				(row.Provider == "openai" && (row.State != "exhausted" || row.Charged != 0)) ||
				(row.Provider == "azure" && (row.State != "settled" || row.Charged != 2*n || row.InputTokens != 5*n || row.OutputTokens != n)) {
				t.Fatal(row)
			}
		case "translation":
			if row.Actor != "" || row.Held != 15 || row.Charged != 0 {
				t.Fatal(row)
			}
		case "line":
			if row.Actor != "" || row.Attempts != 1 || row.Held != 0 {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
}
