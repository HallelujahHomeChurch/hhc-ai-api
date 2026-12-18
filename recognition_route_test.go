package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type modelLedger struct {
	fakeLedger
	models []string
}

func (l *modelLedger) reserve(ctx context.Context, a attempt) error {
	l.models = append(l.models, a.Model)
	return l.fakeLedger.reserve(ctx, a)
}

func TestRecognitionRoute(t *testing.T) {
	const alias = "gpt-6.1-terra"
	const fixed = "gpt-6.1-terra-2026-10-26"
	for _, tc := range []struct {
		name, work, route, response string
		primary, status             int
		want                        string
	}{
		{"primary", "recognition", "terra-v2", alias, 200, 200, alias},
		{"other model", "recognition", "terra-v2", "gpt-6.1-terra-healthcare", 200, 502, alias},
		{"unexpected revision", "recognition", "terra-v2", fixed, 200, 502, alias},
		{"missing", "recognition", "terra-v2", "", 404, 502, alias},
		{"quota", "recognition", "terra-v2", fixed, 429, 200, alias + ",secondary"},
		{"verified Azure deployment", "recognition", "terra-v2", "hhc-bulletin-ai", 429, 200, alias + ",hhc-bulletin-ai"},
		{"duplicate", "recognition", "terra-v2,terra-v2", alias, 200, 400, ""},
		{"wrong Azure version", "recognition", "terra-v2", alias, 429, 502, alias + ",secondary"},
		{"legacy", "recognition", "", fixed, 200, 200, fixed},
		{"invalid", "recognition", "other", alias, 200, 400, ""},
		{"evaluation", "evaluation", "", fixed, 200, 200, fixed},
		{"evaluation drift", "evaluation", "", alias, 200, 502, fixed},
		{"evaluation override", "evaluation", "terra-v2", alias, 200, 400, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := configFixture()
			l := &modelLedger{}
			s, e := configure(func(k string) string { return env[k] }, l)
			if e != nil {
				t.Fatal(e)
			}
			rt := s.routes[tc.work]
			if tc.name == "verified Azure deployment" {
				rt.Azure.Model = "hhc-bulletin-ai"
			}
			var sent []string
			rt.send = func(_ context.Context, p string, b []byte) (Result, error) {
				var m struct{ Model string }
				if json.Unmarshal(b, &m) != nil {
					t.Fatal("payload")
				}
				sent = append(sent, m.Model)
				if p == "openai" && tc.primary != 200 {
					return Result{Status: tc.primary, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
				}
				return Result{Status: 200, Body: []byte(strings.ReplaceAll(reply, "fixture", tc.response))}, nil
			}
			s.routes[tc.work] = rt
			r := httptest.NewRequest("POST", fixturePath(tc.work), strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+rt.token)
			r.Header.Set("X-Request-ID", uuid.NewString())
			fixtureHeaders(r, rt, tc.work)
			if tc.route != "" {
				r.Header["X-Ai-Recognition-Route"] = strings.Split(tc.route, ",")
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.status || strings.Join(sent, ",") != tc.want || strings.Join(l.models, ",") != tc.want {
				t.Fatal(w.Code, sent, l.models)
			}
			if w.Code == 200 && (w.Header().Get("X-AI-Model") != sent[len(sent)-1] || !strings.Contains(w.Body.String(), `"model":"`+tc.response+`"`)) {
				t.Fatal("model metadata")
			}
		})
	}
}
