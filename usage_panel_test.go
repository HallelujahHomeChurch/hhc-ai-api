package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUsageAdminOnly(t *testing.T) {
	for _, mode := range []string{"valid", "revoked", "user", "stale", "forged", "bad-upstream"} {
		t.Run(mode, func(t *testing.T) {
			a := agentSetup(t, "ai:webui:use")
			g := a.g
			g.desk = &desk{token: opaque(), ai: "https://hhc-ai-api.internal.test.region.azurecontainerapps.io"}
			if mode == "user" {
				a.role = "user"
				v := g.sessions["one"]
				v.role = "user"
				g.sessions["one"] = v
			}
			iam := g.client.Transport
			calls := 0
			g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != g.desk.ai+uiBase+"/usage" {
					return iam.RoundTrip(r)
				}
				calls++
				if r.Method != "GET" || len(r.Header) != 1 || r.Header.Get("Authorization") != "Bearer "+g.desk.token {
					t.Fatal("untrusted request")
				}
				if mode == "revoked" {
					a.role = "user"
				}
				data, _ := json.Marshal(usageReport{Month: "2026-12", Total: 15, Caps: map[string]int64{"openai": 10, "azure": 5}, Rows: []usageRow{{Actor: strings.Repeat("b", 64), Workload: "webui"}}})
				if mode == "bad-upstream" {
					data = []byte("detail")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})
			r := httptest.NewRequest("POST", "/hhc/usage", strings.NewReader("{}"))
			r.Host = "ai.alive.org.tw"
			r.AddCookie(&http.Cookie{Name: sid, Value: "one"})
			r.Header.Set("Origin", uiOrigin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Document-Session", tabID(r))
			if mode == "stale" {
				r.Header.Set("X-Document-Session", "other")
			}
			if mode == "forged" {
				r.Header.Add("X-Document-Session", "other")
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if (mode == "valid") != (w.Code == 200) || strings.Contains(w.Body.String(), "detail") || strings.Contains(w.Body.String(), strings.Repeat("b", 13)) || (mode == "valid" && !strings.Contains(w.Body.String(), strings.Repeat("b", 12))) {
				t.Fatalf("unexpected status %d", w.Code)
			}
			if calls > 0 && (mode == "user" || mode == "stale" || mode == "forged") {
				t.Fatal("unauthorized fetch")
			}
		})
	}
}
func TestMeteredChatIdentity(t *testing.T) {
	token := opaque()
	var actor string
	h := new(accessGate).chatBridge("https://hhc-ai-api.internal.test.region.azurecontainerapps.io", token, localIAM(func(r *http.Request) (*http.Response, error) {
		actor = r.Header.Get("X-HHC-AI-Actor")
		if r.Header.Get("X-OpenWebUI-User-Email") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("identity leak")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	for _, user := range []string{"", "fake", "owner@staff.invalid", agentFixtureID + "@staff.invalid"} {
		r := httptest.NewRequest("POST", "/chat/completions", strings.NewReader("{}"))
		r.Host = "127.0.0.1:8082"
		r.Header.Set("X-OpenWebUI-User-Email", user)
		r.Header.Set("X-HHC-AI-Actor", strings.Repeat("f", 64))
		h.ServeHTTP(httptest.NewRecorder(), r)
		if (user == agentFixtureID+"@staff.invalid") != ownerPrefix.MatchString(actor) || actor == strings.Repeat("f", 64) {
			t.Fatal("wrong attribution")
		}
	}
}
