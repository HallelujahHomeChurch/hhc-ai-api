package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func testDB(t *testing.T) database {
	t.Helper()
	dsn := os.Getenv("AI_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not supplied")
	}
	db, e := sql.Open("pgx", dsn)
	if e != nil {
		t.Fatal("database unavailable")
	}
	t.Cleanup(func() { db.Close() })
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, e = db.Exec("create schema " + name); e != nil {
		t.Fatal("create test schema")
	}
	t.Cleanup(func() { db.Exec("drop schema " + name + " cascade") })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	scoped, e := sql.Open("pgx", dsn+sep+"search_path="+name)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { scoped.Close() })
	if _, e = scoped.Exec(schema); e != nil {
		t.Fatal(e)
	}
	return database{DB: scoped}
}
func TestMultiReplica(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Go(func() {
			a := attempt{uuid.NewString(), "openai", []string{"line", "assistant", "recognition", "translation"}[i%4], "fixture", 50, 250, nil, ""}
			if e := db.reserve(ctx, a); e == nil {
				n.Add(1)
				if db.reserve(ctx, a) != errDuplicate {
					t.Error("duplicate")
				}
			} else if e != errCap {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if n.Load() != 5 {
		t.Fatal(n.Load())
	}
}
func configFixture() map[string]string {
	env := map[string]string{"AI_OPENAI_MONTHLY_MICROS": "100000000", "AI_AZURE_MONTHLY_MICROS": "50000000", "AI_AZURE_POLICY": "synthetic", "AI_AZURE_ENDPOINT": "https://fixture.openai.azure.com", "AI_OPENAI_PROXY_URL": "http://proxy.invalid", "AI_OPENAI_API_KEY": "synthetic", "AZURE_CLIENT_ID": "11111111-2222-4333-8444-555555555555"}
	plans := map[string]policy{}
	for work, name := range owner {
		if work == "webui" {
			continue
		}
		env["AI_"+name+"_TOKEN"] = strings.Repeat(name, 12)
		if work == "embedding" {
			price := tariff{Model: "text-embedding-3-small", InputMicrosPerMillion: 20000}
			plans[work] = policy{price, price, 0}
			continue
		}
		plans[work] = policy{tariff{"gpt-6.1-terra-2026-10-26", 1000000, 1000000, nil, 0, 0}, tariff{"secondary", 1000000, 1000000, nil, 0, 0}, outputs[work]}
	}
	b, _ := json.Marshal(plans)
	env["AI_ROUTES_JSON"] = string(b)
	return env
}
func TestPoolHTTP(t *testing.T) {
	db := testDB(t)
	env := configFixture()
	s, e := configure(func(k string) string { return env[k] }, db)
	if e != nil {
		t.Fatal(e)
	}
	for work, rt := range s.routes {
		rt.send = func(ctx context.Context, p string, data []byte) (Result, error) {
			if work == "embedding" {
				return vectorReply(), nil
			}
			if work == "recognition" && p == "openai" {
				return Result{Status: 429, Body: []byte(`{"error":{"code":"credit_balance_exhausted"}}`)}, nil
			}
			return Result{Status: 200, Body: []byte(strings.ReplaceAll(reply, "fixture", "gpt-6.1-terra-2026-10-26"))}, nil
		}
		s.routes[work] = rt
	}
	ts := httptest.NewTLSServer(s)
	defer ts.Close()
	for work, name := range owner {
		if work == "webui" {
			continue
		}
		r, _ := http.NewRequest("POST", ts.URL+fixturePath(work), strings.NewReader(fixtureBody(work)))
		r.Header.Set("X-AI-Expected-OpenAI", "gpt-6.1-terra-2026-10-26")
		r.Header.Set("X-AI-Expected-Azure", "secondary")
		fixtureHeaders(r, s.routes[work], work)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+env["AI_"+name+"_TOKEN"])
		r.Header.Set("X-Request-ID", uuid.NewString())
		res, e := ts.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || (work == "recognition") != (res.Header.Get("X-AI-Provider") == "azure") {
			t.Fatal(work, res.StatusCode)
		}
	}
	rows, e := db.report(t.Context())
	if e != nil || len(rows) != 9 {
		t.Fatal(e, len(rows))
	}
	for provider, want := range map[string]int{"openai": 331, "azure": 55} {
		var charged, reserved int
		if err := db.QueryRow("select charged,reserved from ai_budget where provider=$1", provider).Scan(&charged, &reserved); err != nil || charged != want || reserved != 0 {
			t.Fatal(provider, charged, reserved, err)
		}
	}
}
func TestIsolation(t *testing.T) {
	for _, k := range []string{"AZURE_CLIENT_ID", "AI_LINE_TOKEN", "AI_OPENAI_PROXY_URL", "AI_AZURE_POLICY", "AI_OPENAI_API_KEY", "AI_ROUTES_JSON", "AI_AZURE_MONTHLY_MICROS"} {
		env := configFixture()
		delete(env, k)
		if _, err := configure(func(k string) string { return env[k] }, &fakeLedger{}); err == nil {
			t.Fatal(k)
		}
	}
	env := configFixture()
	env["AI_CMS_TOKEN"] = env["AI_LINE_TOKEN"]
	if _, err := configure(func(k string) string { return env[k] }, &fakeLedger{}); err == nil {
		t.Fatal("shared secrets")
	}
}
func TestHeld(t *testing.T) {
	db := testDB(t)
	for i, state := range []string{"unknown", "settled", "rejected"} {
		a := attempt{uuid.NewString(), "openai", fmt.Sprint(i), "fixture", 100, 1000, nil, ""}
		if db.reserve(t.Context(), a) != nil || db.finish(t.Context(), a, state, 0, 0, 0, 0) != nil {
			t.Fatal(state)
		}
		if db.finish(t.Context(), a, state, 0, 0, 0, 0) != errDuplicate {
			t.Fatal("double settlement")
		}
	}
	var held int
	if err := db.QueryRow("select reserved from ai_budget").Scan(&held); err != nil || held != 100 {
		t.Fatal(held, err)
	}
}

func TestLineContinuation(t *testing.T) {
	db := testDB(t)
	var calls []string
	s := fixture(db, func(_ context.Context, p string, _ []byte) (Result, error) {
		calls = append(calls, p)
		if p == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
		}
		return Result{Status: 200, Body: []byte(reply)}, nil
	})
	send := func(id, content string, continuation bool) int {
		r := httptest.NewRequest("POST", "/priv/v1/line/responses", strings.NewReader(content))
		r.Header.Set("Authorization", "Bearer line")
		r.Header.Set("X-Request-ID", id)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-AI-Expected-OpenAI", "fixture")
		r.Header.Set("X-AI-Expected-Azure", "deployment")
		if continuation {
			r.Header.Set("X-AI-Continue", "azure")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if !continuation && (w.Header().Get("X-AI-Continue") != "azure" || w.Header().Get("X-AI-Outcome") != "unbilled") {
			t.Fatal("missing challenge")
		}
		if w.Code == 410 && w.Header().Get("X-AI-Outcome") != "unbilled" {
			t.Fatal("expired reservation stuck")
		}
		if continuation && w.Code == 409 && w.Header().Get("X-AI-Outcome") != "" {
			t.Fatal("duplicate outcome incorrectly released")
		}
		return w.Code
	}
	id := uuid.NewString()
	if send(id, body, true) != 409 || send(id, body, false) != 409 || send(id, body+" ", true) != 409 || send(id, body, true) != 200 || send(id, body, true) != 409 {
		t.Fatal(calls)
	}
	id = uuid.NewString()
	if send(id, body, false) != 409 {
		t.Fatal("quota")
	}
	if _, err := db.Exec("update ai_attempt set updated_at=now()-interval '11 seconds' where request_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if send(id, body, true) != 410 || strings.Join(calls, ",") != "openai,azure,openai" {
		t.Fatal(calls)
	}
	id = uuid.NewString()
	if send(id, body, false) != 409 {
		t.Fatal("quota")
	}
	// Advance relative age inside the last budget write, after challenge admission.
	if _, err := db.Exec(`create function age_challenge() returns trigger language plpgsql as $$
 begin
 update ai_attempt set updated_at=clock_timestamp()-interval '11 seconds' where provider='openai' and state='exhausted';
 return new;
 end $$;
 create trigger age_challenge after update on ai_budget for each row when(new.provider='azure') execute function age_challenge();`); err != nil {
		t.Fatal(err)
	}
	if send(id, body, true) != 410 || strings.Join(calls, ",") != "openai,azure,openai,openai" {
		t.Fatal("expired during budget wait")
	}
	var n int
	if err := db.QueryRow("select count(*) from ai_attempt where provider='azure' and request_id=$1", id).Scan(&n); err != nil || n != 0 {
		t.Fatal("unexpected hold")
	}

}
