package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

type nativeVectorLedger struct {
	fakeLedger
	record []attempt
	costs  []int64
}

func (l *nativeVectorLedger) reserve(ctx context.Context, a attempt) error {
	if err := l.fakeLedger.reserve(ctx, a); err != nil {
		return err
	}
	l.record = append(l.record, a)
	return nil
}
func (l *nativeVectorLedger) finish(ctx context.Context, a attempt, state string, in, out, cost int64, status int) error {
	l.costs = append(l.costs, cost)
	return l.fakeLedger.finish(ctx, a, state, in, out, cost, status)
}
func TestPrivateWebUIEmbeddings(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	l := &nativeVectorLedger{}
	s, e := configure(func(k string) string { return env[k] }, l)
	if e != nil {
		t.Fatal(e)
	}
	vector := s.routes["embedding"]
	web := s.routes["webui"]
	var batch int
	vector.send = func(_ context.Context, p string, raw []byte) (Result, error) {
		var req struct {
			Model, Encoding string
			Dimensions      int
			Input           []string
		}
		var m map[string]any
		if json.Unmarshal(raw, &req) != nil || json.Unmarshal(raw, &m) != nil || req.Model != embeddingModel || req.Dimensions != 1536 || m["encoding_format"] != "float" || len(req.Input) != batch || len(m) != 4 {
			t.Fatal("provider contract", string(raw))
		}
		if len(web.slots) != 1 || len(vector.slots) != 0 {
			t.Fatal("embedding did not use WebUI shared slots")
		}
		if p == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
		}
		v := make([]float32, 1536)
		v[0] = 1
		data := make([]any, batch)
		for i := range data {
			data[batch-i-1] = map[string]any{"index": i, "embedding": v}
		}
		b, _ := json.Marshal(map[string]any{"model": embeddingModel, "usage": map[string]int{"prompt_tokens": 50, "total_tokens": 50}, "data": data})
		return Result{Status: 200, Body: b}, nil
	}
	s.routes["embedding"] = vector
	actor := strings.Repeat("a", 64)
	call := func(path, token, data string, continuation bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if path == uiBase+"/embeddings" {
			r.Header.Set("X-HHC-AI-Actor", actor)
		}
		if continuation {
			r.Header.Set("X-AI-Continue", "azure")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	valid := `{"model":"text-embedding-3-small","input":"a"}`
	for _, invalid := range []string{
		`{"model":"other","input":"a"}`,
		`{"model":"text-embedding-3-small","input":[""]}`,
		`{"model":"text-embedding-3-small","input":[]}`,
		`{"model":"text-embedding-3-small","input":"a","encoding_format":"base64"}`,
		`{"model":"text-embedding-3-small","input":"a","dimensions":384}`,
		`{"model":"text-embedding-3-small","input":"a","user":"arbitrary"}`,
	} {
		if w := call(uiBase+"/embeddings", web.token, invalid, false); w.Code != 400 {
			t.Errorf("accepted invalid %s: %d", invalid, w.Code)
		}
	}
	if call(uiBase+"/embeddings", vector.token, valid, false).Code != 403 ||
		call("/priv/v1/embedding/embeddings", web.token, valid, false).Code != 403 ||
		call(uiBase+"/embeddings", web.token, valid, true).Code != 400 || len(l.record) != 0 {
		t.Fatal("embedding authorization or continuation boundary")
	}
	for _, input := range []string{`"a"`, `["a","b","c","d","e"]`} {
		batch = 1
		if strings.HasPrefix(input, "[") {
			batch = 5
		}
		w := call(uiBase+"/embeddings", web.token, `{"model":"text-embedding-3-small","input":`+input+`}`, false)
		if w.Code != 200 || w.Header().Get("X-AI-Continue") != "" || w.Header().Get("X-AI-Provider") != "azure" {
			t.Fatal("native embedding", w.Code)
		}
		if _, ok := vectorUsage(w.Body.Bytes(), batch); !ok {
			t.Fatal("invalid vectors")
		}
		var response struct{ Data []struct{ Index int } }
		if json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Data) != batch {
			t.Fatal("invalid ordered response")
		}
		for i, row := range response.Data {
			if row.Index != i {
				t.Fatal("unordered vectors")
			}
		}
	}
	if len(l.record) != 4 || len(l.costs) != 4 || l.costs[1] != 1 || l.costs[3] != 1 {
		t.Fatal("embedding ledger costs", l.costs)
	}
	for _, a := range l.record {
		if a.Workload != "webui" || a.Actor != actor || a.Model != embeddingModel || a.Reserve <= 0 || len(a.Binding) != 0 {
			t.Fatal("embedding ledger attribution", a.Workload, a.Model)
		}
	}
	l.deny = "openai"
	if w := call(uiBase+"/embeddings", web.token, valid, false); w.Code != 429 || len(l.record) != 4 {
		t.Fatal("embedding budget bypass")
	}
}
