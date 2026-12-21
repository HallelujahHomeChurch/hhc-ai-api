package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestBudgetConfig(t *testing.T) {
	providers := map[string]int64{"openai": 100, "azure": 50}
	plans := map[string]policy{"line": {}, "recognition": {}}
	if v, e := parseBudget("", providers, plans); e != nil || v != nil {
		t.Fatal("unexpected default")
	}
	for _, invalid := range []string{
		`null`, `{}`, `{"total":151,"workloads":{"line":{"cap":10}}}`,
		`{"total":100,"workloads":{"summary":{"cap":20}}}`,
		`{"total":100,"workloads":{"line":{"cap":20,"cap":30}}}`,
		`{"total":100,"workloads":{"line":{"cap":20,"other":1}}}`,
		`{"total":100,"workloads":{"line":{"cap":0}}}`,
		`{"total":100,"workloads":{"line":{"cap":20,"azure":-1}}}`,
		`{"total":100,"workloads":{"line":{"cap":20,"azure":11,"openai":10}}}`,
		`{"total":130,"workloads":{"line":{"cap":90,"azure":40},"recognition":{"cap":80,"azure":20}}}`,
		`{"total":100,"workloads":{"line":{"cap":90,"openai":80},"recognition":{"cap":80,"azure":30}}}`,
	} {
		if _, err := parseBudget(invalid, providers, plans); err == nil {
			t.Error(invalid)
		}
	}
}

func budgetAttempt(p, w string, n int64) attempt {
	return attempt{ID: uuid.NewString(), Provider: p, Workload: w, Model: "fixture", Reserve: n, Cap: 100}
}

func TestBudgetProtection(t *testing.T) {
	d := testDB(t)
	ctx := t.Context()
	old := budgetAttempt("openai", "summary", 50)
	if err := d.reserve(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := d.finish(ctx, old, "settled", 0, 0, 20, 200); err != nil {
		t.Fatal(err)
	}
	d.budget = &budgetPolicy{150, map[string]map[string]int64{"line": {"cap": 40, "openai": 40}, "recognition": {"cap": 50, "azure": 25}}}
	for _, tc := range []struct {
		a    attempt
		want error
	}{
		{budgetAttempt("openai", "evaluation", 41), errCap}, // provider's protected LINE allocation
		{budgetAttempt("openai", "evaluation", 40), nil},
		{budgetAttempt("azure", "summary", 26), errCap}, // total protects both providers
		{budgetAttempt("azure", "summary", 25), nil},
		{budgetAttempt("openai", "line", 40), nil},
		{budgetAttempt("azure", "recognition", 25), nil},
	} {
		if err := d.reserve(ctx, tc.a); err != tc.want {
			t.Fatal(tc.a, err)
		}
	}
	var sum int64
	if err := d.QueryRow("select sum(reserved+charged) from ai_budget").Scan(&sum); err != nil || sum != 150 {
		t.Fatal(err, sum)
	}
}

func TestBudgetRetention(t *testing.T) {
	d := testDB(t)
	d.budget = &budgetPolicy{150, map[string]map[string]int64{"webui": {"cap": 30}}}
	ctx := t.Context()
	a := budgetAttempt("openai", "webui", 30)
	if err := d.reserve(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.finish(ctx, a, "exhausted", 0, 0, 0, 429); err != nil {
		t.Fatal(err)
	}
	a.Provider = "azure"
	if err := d.reserve(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.finish(ctx, a, "unknown", 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	alt := budgetAttempt("openai", "webui", 1)
	alt.Model = "fixture-alternate"
	if err := d.reserve(ctx, alt); err != errCap {
		t.Fatal(err)
	}
	// Another use can take exactly the remaining 120, so the unknown hold
	// was counted only once, while the exhausted attempt released its hold.
	for _, p := range []string{"azure", "openai"} {
		if err := d.reserve(ctx, budgetAttempt(p, "summary", 60)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.reserve(ctx, budgetAttempt("openai", "summary", 1)); err != errCap {
		t.Fatal(err)
	}
	// Move the synthetic attempts and their balances to the previous month.
	if _, err := d.Exec(`insert into ai_budget select (period-interval '1 month')::date,provider,reserved,charged from ai_budget;
 update ai_attempt set period=period-interval '1 month';
 delete from ai_budget where period=date_trunc('month',now() at time zone 'Asia/Taipei')::date`); err != nil {
		t.Fatal(err)
	}
	if err := d.reserve(ctx, alt); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetRace(t *testing.T) {
	for _, cap := range []int64{20, 30} {
		d := testDB(t)
		d.budget = &budgetPolicy{30, map[string]map[string]int64{"summary": {"cap": cap}}}
		var n atomic.Int64
		var wg sync.WaitGroup
		for i := range 24 {
			wg.Go(func() {
				a := budgetAttempt([]string{"openai", "azure"}[i%2], "summary", 10)
				if err := d.reserve(t.Context(), a); err == nil {
					n.Add(10)
				} else if err != errCap {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n.Load() != cap {
			t.Fatal(n.Load())
		}
	}
}

func TestBudgetHTTP(t *testing.T) {
	env := configFixture()
	env["AI_BUDGET_JSON"] = `{"total":100,"workloads":{"translation":{"cap":1}}}`
	s, err := configure(func(k string) string { return env[k] }, testDB(t))
	if err != nil {
		t.Fatal(err)
	}
	r := s.routes["translation"]
	r.send = func(context.Context, string, []byte) (Result, error) {
		t.Fatal("provider called")
		return Result{}, nil
	}
	s.routes["translation"] = r
	w := invoke(s, "translation", r.token, body)
	if w.Code != 429 || w.Header().Get("X-AI-Outcome") != "unbilled" || w.Header().Get("X-AI-Continue") != "" {
		t.Fatal(w.Code, w.Header())
	}
}

func TestBudgetContinuationRollback(t *testing.T) {
	d := testDB(t)
	d.budget = &budgetPolicy{100, map[string]map[string]int64{"line": {"cap": 50}}}
	ctx := t.Context()
	a := budgetAttempt("openai", "line", 50)
	a.Binding = []byte("synthetic")
	if err := d.reserve(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.finish(ctx, a, "exhausted", 0, 0, 0, 429); err != nil {
		t.Fatal(err)
	}
	a.Provider = "azure"
	a.Reserve = 51
	if err := d.reserve(ctx, a); err != errCap {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow("select count(*) from ai_attempt where provider='azure' or binding is null").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	a.Reserve = 50
	if err := d.reserve(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := d.reserve(ctx, a); err != errDuplicate {
		t.Fatal(err)
	}
}
