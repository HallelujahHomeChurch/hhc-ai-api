package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Use the real attempt and budget tables. The native Open WebUI has verified
// user context on system-model calls and each simultaneous comparison route.
func TestNativeBackgroundAndParallelAccounting(t *testing.T) {
	db := testDB(t)
	env := nativeInferenceEnv(t)
	s, err := configure(func(key string) string { return env[key] }, db)
	if err != nil {
		t.Fatal(err)
	}
	const a = "22222222-2222-4222-8222-222222222222"
	const b = "33333333-3333-4333-8333-333333333333"
	entered := make(chan string, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	var revoked atomic.Bool
	for _, tier := range chatTiers {
		rt := s.routes[tier.Key]
		rt.send = func(ctx context.Context, provider string, data []byte) (Result, error) {
			var request struct {
				Model string
				Store bool
			}
			if json.Unmarshal(data, &request) != nil || request.Model != tier.Primary || provider != "openai" || request.Store {
				t.Error("unexpected native provider contract")
			}
			calls.Add(1)
			if strings.Contains(string(data), "parallel-comparison") {
				entered <- request.Model
				select {
				case <-release:
				case <-ctx.Done():
					return Result{}, ctx.Err()
				}
			}
			return Result{Status: 200, Body: []byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture"}]}],"usage":{"input_tokens":12,"output_tokens":6}}`)}, nil
		}
		s.routes[tier.Key] = rt
	}
	handler, err := nativeInferenceHandler(s, func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	native := handler.(*nativeInference)
	native.client.Transport = nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != nativeUserInfoURL || r.Method != http.MethodGet {
			t.Error("unexpected live authority path")
			return nil, ErrUnavailable
		}
		subject := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer fixture-")
		if subject != a && subject != b || subject == a && revoked.Load() {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
		raw, _ := json.Marshal(map[string]any{"sub": subject, "email": "fixture@example.invalid", "email_verified": true,
			"hhc_webui_email": subject + "@staff.invalid", "auth_version": 1, "roles": []string{"user"}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
	invoke := func(subject, alias, task string, title bool) (int, string) {
		body := map[string]any{"model": alias, "stream": false,
			"messages": []map[string]string{
				{"role": "system", "content": "Fixture shared assistant rules"},
				{"role": "user", "content": task},
			}}
		if title {
			body["max_tokens"] = 1000
		}
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, nativeInferenceBase+"/chat/completions", strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer fixture-"+subject)
		r.Header.Set(nativeUserJWTHeader, testSignedNativeUser(subject, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Unix()))
		// A caller's ID is ignored, even if two comparisons reuse it.
		r.Header.Set("X-Request-ID", "11111111-1111-4111-8111-111111111111")
		r.Header.Set("X-OpenWebUI-Chat-Id", "same-chat")
		w := httptest.NewRecorder()
		native.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, task := range []string{"Generate a concise title summarizing the chat history", "Generate 1-3 broad tags", "Predict 3-5 useful messages", "Review the completed conversation turn"} {
		if status, body := invoke(a, alias, task, strings.HasPrefix(task, "Generate a concise")); status != 200 || !strings.Contains(body, "fixture") {
			t.Fatal("native system-model request", status)
		}
	}
	// Both comparison routes must admit before either completes.
	var wg sync.WaitGroup
	var statuses [2]int
	for i, model := range []string{alias, "gpt-6.1-terra"} {
		wg.Go(func() { statuses[i], _ = invoke(a, model, "parallel-comparison", false) })
	}
	models := map[string]bool{}
	for len(models) < 2 {
		select {
		case model := <-entered:
			models[model] = true
		case <-time.After(5 * time.Second):
			close(release)
			wg.Wait()
			t.Fatal("two authenticated models could not execute concurrently")
		}
	}
	close(release)
	wg.Wait()
	if statuses != [2]int{200, 200} || !models["gpt-6-luna"] || !models["gpt-6.1-terra"] {
		t.Fatal("parallel model selection", statuses)
	}
	if status, _ := invoke(b, alias, "fixture other user", false); status != 200 {
		t.Fatal("second account", status)
	}
	revoked.Store(true)
	if status, _ := invoke(a, alias, "Review the completed conversation turn", false); status != 401 {
		t.Fatal("revoked native background call accepted", status)
	}
	expectedActor := func(subject string) string {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		attachActor(r, subject+"@staff.invalid", env["AI_WEBUI_TOKEN"])
		return r.Header.Get("X-HHC-AI-Actor")
	}
	var total, distinct, charged, actorA, actorB, terra, suppliedID int
	err = db.QueryRow(`SELECT count(*),count(DISTINCT request_id),
 count(*) FILTER (WHERE state='settled' AND charged>0 AND workload='webui'),
 count(*) FILTER (WHERE actor=$1),count(*) FILTER (WHERE actor=$2),
 count(*) FILTER (WHERE model='gpt-6.1-terra'),
 count(*) FILTER (WHERE request_id='11111111-1111-4111-8111-111111111111')
 FROM ai_attempt`, expectedActor(a), expectedActor(b)).Scan(&total, &distinct, &charged, &actorA, &actorB, &terra, &suppliedID)
	if err != nil || calls.Load() != 7 || total != 7 || distinct != 7 || charged != 7 || actorA != 6 || actorB != 1 || terra != 1 || suppliedID != 0 {
		t.Fatal("native ledger accounting", err, total, distinct, charged, actorA, actorB, terra, suppliedID)
	}
	var chargedTotal, budgetTotal, holds int64
	if db.QueryRow("SELECT sum(charged) FROM ai_attempt").Scan(&chargedTotal) != nil ||
		db.QueryRow("SELECT sum(charged),sum(reserved) FROM ai_budget").Scan(&budgetTotal, &holds) != nil ||
		chargedTotal <= 0 || budgetTotal != chargedTotal || holds != 0 {
		t.Fatal("shared budget settlement", chargedTotal, budgetTotal, holds)
	}
}
