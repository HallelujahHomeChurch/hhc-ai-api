package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const vectorBody = `{"model":"text-embedding-3-small","input":["test"],"dimensions":1536,"encoding_format":"float"}`

func fixtureBody(work string) string {
	if work == "embedding" {
		return vectorBody
	}
	return body
}
func fixturePath(work string) string {
	if work == "embedding" {
		return "/priv/v1/embedding/embeddings"
	}
	return "/priv/v1/" + work + "/responses"
}
func fixtureHeaders(r *http.Request, rt route, work string) {
	r.Header.Set("X-AI-Expected-OpenAI", rt.OpenAI.Model)
	r.Header.Set("X-AI-Expected-Azure", rt.Azure.Model)
	if work == "evaluation" {
		r.Header.Set("X-AI-Expected-Revision", rt.OpenAI.Model)
	}
	if work == "embedding" {
		r.Header.Set("X-AI-Embedding-Version", "shared-text-embedding-3-small-v1")
	}
}
func vectorReply() Result {
	v := make([]float32, 1536)
	v[0] = 1
	b, _ := json.Marshal(map[string]any{"model": "text-embedding-3-small", "usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3}, "data": []any{map[string]any{"index": 0, "embedding": v}}})
	return Result{Status: 200, Body: b}
}
func TestEmbeddingValidation(t *testing.T) {
	for _, v := range []string{`[]`, `[""]`, `["1","2","3","4","5"]`, `["` + strings.Repeat("x", 2001) + `"]`, `["test"],"user":"x"`} {
		if m, _ := validate([]byte(strings.Replace(vectorBody, `["test"]`, v, 1)), "embedding", 0); m != nil {
			t.Error("unsafe input")
		}
	}
	for _, k := range []string{"index", "model", "embedding", "total_tokens", "prompt_tokens"} {
		if _, ok := vectorUsage([]byte(strings.Replace(string(vectorReply().Body), `"`+k+`"`, `"other"`, 1)), 1); ok {
			t.Error(k)
		}
	}
}

func TestEmbeddingTariffMatchesLINEV1(t *testing.T) {
	for _, price := range []int64{19999, 20000, 20001} {
		if (tariff{Model: embeddingModel, InputMicrosPerMillion: price}).valid("embedding") != (price == 20000) {
			t.Fatalf("mismatched LINE v1 accounting rate %d", price)
		}
	}
}
