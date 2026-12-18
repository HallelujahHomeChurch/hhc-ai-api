package main

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const body = `{"model":"ignored","store":false,"background":false,"input":"synthetic","max_output_tokens":64}`
const reply = `{"model":"fixture","status":"completed","output":[],"usage":{"input_tokens":13,"output_tokens":42}}`

type fakeLedger struct {
	attempts []string
	states   []string
	deny     string
}

func (f *fakeLedger) reserve(_ context.Context, a attempt) error {
	if f.deny == a.Provider {
		return errCap
	}
	f.attempts = append(f.attempts, a.Provider)
	return nil
}
func (f *fakeLedger) finish(_ context.Context, a attempt, state string, in, out, cost int64, status int) error {
	f.states = append(f.states, state)
	return nil
}
func invoke(s http.Handler, work, token, data string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", fixturePath(work), strings.NewReader(data))
	r.Header.Set("X-AI-Expected-OpenAI", "fixture")
	r.Header.Set("X-AI-Expected-Azure", "deployment")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Request-ID", uuid.NewString())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestSwitch(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		sw     bool
	}{
		{200, "", false}, {429, "credit_balance_exhausted", true}, {429, "insufficient_quota", true}, {429, "project_spend_limit_exceeded", true}, {429, "api_key_spend_limit_exceeded", true}, {429, "organization_usage_limit_exceeded", true}, {429, "organization_spend_limit_exceeded", true}, {429, "rate_limit_exceeded", false}, {429, "", false}, {500, "credit_balance_exhausted", false}, {403, "forbidden", false}, {401, "", false}, {0, "", false}, {302, "", false}} {
		t.Run(fmt.Sprint(tc.status, tc.code), func(t *testing.T) {
			f := &fakeLedger{}
			n := 0
			s := fixture(f, func(ctx context.Context, p string, b []byte) (Result, error) {
				n++
				if strings.Contains(string(b), "ignored") {
					t.Fatal("caller selected model")
				}
				if n == 1 && tc.status != 200 {
					return Result{Status: tc.status, Body: []byte(fmt.Sprintf(`{"error":{"code":%q,"message":"sensitive"}}`, tc.code))}, nil
				}
				return Result{Status: 200, Body: []byte(reply)}, nil
			})
			w := invoke(s, "translation", "line", body)
			if strings.Contains(w.Body.String(), "sensitive") {
				t.Fatal("provider error leaked")
			}
			if tc.sw {
				if n != 2 || w.Code != 200 || strings.Join(f.attempts, ",") != "openai,azure" || strings.Join(f.states, ",") != "exhausted,settled" {
					t.Fatal(n, w.Code, f)
				}
			} else if n != 1 || (tc.status == 200) != (w.Code == 200) {
				t.Fatal(n, w.Code)
			}
			if tc.sw {
				if invoke(s, "translation", "line", body).Header().Get("X-AI-Provider") != "openai" {
					t.Fatal("recovery")
				}
			}
		})
	}
}
func TestBoundary(t *testing.T) {
	f := &fakeLedger{}
	s := fixture(f, func(context.Context, string, []byte) (Result, error) {
		t.Fatal("unexpected inference")
		return Result{}, nil
	})
	for _, p := range []string{`{"input":"x","store":true}`, `{"input":"x","store":false,"tools":[{"type":"web_search"}]}`, `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://invalid.invalid"}]}],"store":false}`, `{"input":"x","store":false,"previous_response_id":"x"}`, `{"input":"x","store":false,"stream":true}`, `{"input":"x","store":false,"max_output_tokens":900000}`, `{"input":"x","store":false,"store":true}`} {
		if w := invoke(s, "line", "line", p); w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	if invoke(s, "line", "assistant", body).Code != 403 {
		t.Fatal("scope")
	}
	f.deny = "openai"
	if invoke(s, "line", "line", body).Code != 429 {
		t.Fatal("cap")
	}
}

func fixture(l ledger, send func(context.Context, string, []byte) (Result, error)) *service {
	rt := route{policy: policy{OpenAI: tariff{"fixture", 1000000, 1000000, nil, 0, 0}, Azure: tariff{"deployment", 1000000, 1000000, nil, 0, 0}, MaxOutput: 2048}, token: "line", slots: make(chan struct{}, 4), send: send}
	return &service{map[string]route{"line": rt, "translation": rt}, l, map[string]int64{"openai": 10000000, "azure": 10000000}}
}

func TestSharedCacheTariff(t *testing.T) {
	read := int64(50000)
	p := tariff{"synthetic", 1000000, 5000000, &read, 1250000, 2500000}
	d := cacheUsage{Cached: 500, Written: 200}
	d.Parts.Short = 100
	d.Parts.Long = 100
	if n, ok := p.charge(1000, 100, d); !ok || n != 1200 || p.reserve(1000, 100) != 3000 {
		t.Fatal(n, ok)
	}
	d.Parts.Long++
	if _, ok := p.charge(1000, 100, d); ok {
		t.Fatal("ambiguous billing")
	}
}
func TestInvalidLineOutput(t *testing.T) {
	env := configFixture()
	env["AI_ROUTES_JSON"] = strings.ReplaceAll(env["AI_ROUTES_JSON"], "2048", "1024")
	if _, e := configure(func(k string) string { return env[k] }, &fakeLedger{}); e == nil {
		t.Fatal("agent contract mismatch")
	}
}
func TestLineModelMismatchUnbilled(t *testing.T) {
	f := &fakeLedger{}
	s := fixture(f, func(context.Context, string, []byte) (Result, error) {
		t.Fatal("provider called")
		return Result{}, nil
	})
	rt := s.routes["line"]
	rt.Azure.Model = "changed"
	s.routes["line"] = rt
	w := invoke(s, "line", "line", body)
	if w.Code != 400 || w.Header().Get("X-AI-Outcome") != "unbilled" || len(f.attempts) > 0 {
		t.Fatal(w.Code)
	}
}

// Exercise every private workload against all six caller identities before
// any budget reservation or upstream communication can happen.
func TestWorkloadAuthorization(t *testing.T) {
	env := configFixture()
	f := &fakeLedger{}
	s, err := configure(func(k string) string { return env[k] }, f)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{
		"line": "LINE", "assistant": "ASSISTANT", "summary": "CMS", "translation": "CMS",
		"classification": "PDF", "recognition": "PDF", "evaluation": "EVAL", "embedding": "EMBEDDING",
	}
	if len(s.routes) != len(expected) {
		t.Fatal("unexpected workload")
	}
	for work, caller := range expected {
		t.Run(work, func(t *testing.T) {
			rt, ok := s.routes[work]
			if !ok {
				t.Fatal("missing workload")
			}
			rt.send = func(context.Context, string, []byte) (Result, error) {
				t.Fatal("unauthorized provider call")
				return Result{}, nil
			}
			s.routes[work] = rt
			correct := "Bearer " + env["AI_"+caller+"_TOKEN"]
			denied := map[string][]string{
				"missing": nil, "invalid": {"Bearer invalid"}, "duplicate": {correct, correct},
				"provider-key": {"Bearer " + env["AI_OPENAI_API_KEY"]},
				"identity-id":  {"Bearer " + env["AZURE_CLIENT_ID"]},
				"wrong-scheme": {strings.Replace(correct, "Bearer ", "Basic ", 1)},
			}
			for _, other := range []string{"LINE", "ASSISTANT", "CMS", "PDF", "EMBEDDING", "EVAL"} {
				if other != caller {
					denied["cross-"+other] = []string{"Bearer " + env["AI_"+other+"_TOKEN"]}
				}
			}
			for label, headers := range denied {
				r := httptest.NewRequest(http.MethodPost, fixturePath(work), strings.NewReader(body))
				for _, v := range headers {
					r.Header.Add("Authorization", v)
				}
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-Request-ID", uuid.NewString())
				r.Header.Set("X-AI-Expected-OpenAI", rt.OpenAI.Model)
				r.Header.Set("X-AI-Expected-Azure", rt.Azure.Model)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != 403 || w.Header().Get("X-AI-Outcome") != "unbilled" || len(f.attempts) != 0 {
					t.Fatalf("%s: expected rejection before reservation, got %d", label, w.Code)
				}
			}
		})
	}
}
