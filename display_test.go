package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAccountDisplayBoundToCurrentSession(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	const principal = id + "@staff.invalid"
	const real = "fixture@example.invalid"
	for _, tc := range []struct {
		nickname    string
		verified    bool
		name, email string
	}{
		{"同工", true, "同工", real}, {"", true, real, real}, {"", false, "HHC 同工", ""}, {"同工", false, "同工", ""},
	} {
		g := accessGate{origin: uiOrigin, sessions: map[string]accessSession{"synthetic": {user: principal, role: "admin", localToken: "local", access: "test", expiry: time.Now().Add(time.Minute)}}}
		g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			data := fmt.Sprintf(`{"role":"user","email":%q}`, principal)
			if r.URL.String() == accountBase+"/me" {
				data = fmt.Sprintf(`{"id":%q,"nickname":%q,"email":%q,"is_email_verified":%t,"is_active":true,"permissions":["ai:webui:admin"]}`, id, tc.nickname, real, tc.verified)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		})}
		for _, mode := range []string{"bound", "unbound", "wrong-user", "wrong-role", "stale"} {
			g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "stale" || r.Header.Get(trustedUser) != principal || strings.Contains(fmt.Sprint(r.Header), real) {
					t.Fatal("identity crossing")
				}
				email, role := principal, "user"
				if mode == "wrong-user" {
					email = "unrelated@staff.invalid"
				}
				if mode == "wrong-role" {
					role = "admin"
				}
				res := &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"email":%q,"name":"internal","role":%q,"permissions":{"chat":{}}}`, email, role)))}
				err := attachWorkspace(res)
				if mode == "wrong-user" || mode == "wrong-role" {
					if err == nil {
						t.Fatal(mode)
					}
					return
				}
				var out struct {
					Name, Email, Role string
					Permissions       map[string]any
				}
				if err != nil || json.NewDecoder(res.Body).Decode(&out) != nil || out.Role != "user" || out.Permissions == nil || !strings.Contains(res.Header.Get("Cache-Control"), "no-store") {
					t.Fatal(mode)
				}
				if mode == "bound" && (out.Name != tc.name || out.Email != tc.email) || mode == "unbound" && (out.Name != "internal" || out.Email != principal) {
					t.Fatal(mode)
				}
			})
			r := httptest.NewRequest("GET", "/api/v1/auths/", nil)
			r.Host = "ai.alive.org.tw"
			r.AddCookie(&http.Cookie{Name: sid, Value: "synthetic"})
			if mode != "unbound" {
				r.Header.Set("X-Document-Session", tabID(r))
			}
			if mode == "stale" {
				r.Header.Set("X-Document-Session", "wrong")
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if mode == "stale" && w.Code != 403 || mode != "stale" && w.Code != 200 {
				t.Fatal(mode, w.Code)
			}
		}
	}
}
