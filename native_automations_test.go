package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNativeAutomation(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			f := newNativeChildFixture(t)
			g := f.g
			g.admissionToken = strings.Repeat("d", 64)
			g.policySource = func(context.Context, policySpec) (string, error) { return "synthetic rules", nil }
			v := g.sessions[childAccount]
			v.role = role
			v.access = "opaque." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"typ":"access","sub":%q,"client_id":"hhc-webui","auth_version":3,"exp":%d}`, childAccount, time.Now().Unix()+120))) + ".signature"
			g.sessions[childAccount] = v
			next := 200
			web := false
			currentRole := role
			path := "/automation/model"
			raw := `{"prompt":"synthetic instruction"}`
			issued := opaque()
			calls := 0
			g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				reply := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Fatal("human credentials forwarded")
				}
				switch r.URL.String() {
				case admissionOrigin + "/priv/account/v1/ai-webui/admission":
					if r.Method != "POST" || r.Header.Get("X-HHC-Account-Service-Caller") != "hhc-webui" || r.Header.Get("X-HHC-Account-Service-Token") != g.admissionToken {
						t.Fatal("admission scope")
					}
					var data map[string]any
					if json.NewDecoder(r.Body).Decode(&data) != nil || len(data) != 3 || data["version"] != float64(1) || data["userId"] != childAccount || data["authVersion"] != float64(3) {
						t.Fatal("wrong admission identity")
					}
					return reply(next, fmt.Sprintf(`{"version":1,"userId":%q,"authVersion":3,"role":%q,"allowed":true}`, childAccount, currentRole))
				case webuiLocal + automationPrefix + "hhc-validate":
					if r.Header.Get(stageHeader) != issued || r.Header.Get("X-HHC-Account-Service-Token") != "" {
						return reply(403, "")
					}
					issued = ""
					digest := sha256.Sum256([]byte(raw))
					return reply(200, fmt.Sprintf(`{"userId":%q,"authVersion":3,"role":%q,"digest":%q,"path":%q,"model":"hhc-chat","web":%t}`, childAccount, role, hex.EncodeToString(digest[:]), path, web))
				}
				t.Fatal("unexpected route")
				return nil, nil
			})}
			r := httptest.NewRequest("POST", automationPrefix+parentChat+"/toggle", nil)
			r.AddCookie(&http.Cookie{Name: sid, Value: childAccount})
			r.Header.Set("X-HHC-Automation-Mode", "enable")
			r.Header.Set("X-HHC-Automation-Version", strings.Repeat("c", 64))
			if !g.automationRoute(r, v) || r.Header.Get(grantHeader) != role+":3" {
				t.Fatal("owner enable")
			}
			manual := httptest.NewRequest("POST", automationPrefix+parentChat+"/run", nil)
			manual.Header.Set("X-HHC-Automation-Mode", "run")
			manual.Header.Set("X-HHC-Automation-Version", strings.Repeat("c", 64))
			if !g.automationRoute(manual, v) {
				t.Fatal("native run not available")
			}
			manual.ContentLength = 1
			if g.automationRoute(manual, v) {
				t.Fatal("manual variables accepted")
			}
			for _, bad := range []string{"create", parentChat + "/run", parentChat + "/access/update", parentChat + "/token/regenerate", "hooks/123", "hhc-validate"} {
				if g.automationRoute(httptest.NewRequest("POST", automationPrefix+bad, nil), v) {
					t.Fatal(bad)
				}
			}
			g.session(r, true)
			if g.automationRoute(r, v) {
				t.Fatal("enable after logout")
			}
			token := strings.Repeat("a", 64)
			handler := g.chatBridge("https://fixture.invalid", token, localIAM(func(r *http.Request) (*http.Response, error) {
				calls++
				want := httptest.NewRequest("POST", "/", nil)
				attachActor(want, v.user, token)
				if r.URL.Path != uiBase+"/chat/completions" || r.Header.Get("X-HHC-AI-Actor") != want.Header.Get("X-HHC-AI-Actor") || r.Header.Get(stageHeader) != "" || r.Header.Get("Authorization") != "Bearer "+token {
					t.Fatal("wrong actor or credentials")
				}
				b, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(b), "synthetic rules") || strings.Contains(string(b), "tools") != web || strings.Contains(string(b), "search_web") != web {
					t.Fatal("unsafe prompt")
				}
				if payload, stream, _ := chatPayload(b, 4096, false); stream || len(payload) == 0 {
					t.Fatal("model payload denied")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			}))
			run := func(key, prompt string) int {
				r := httptest.NewRequest("POST", path, strings.NewReader(prompt))
				r.Host = "127.0.0.1:8082"
				r.Header.Set(stageHeader, key)
				r.Header.Set("X-OpenWebUI-User-Email", otherChildAccount+"@staff.invalid")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w.Code
			}
			first := issued
			if run(first, raw) != 200 || run(first, raw) != 403 || calls != 1 {
				t.Fatal("logout continuity or replay")
			}
			issued = opaque()
			if run(issued, "changed") != 403 {
				t.Fatal("modified request")
			}
			raw = `{"prompt":"synthetic news","search":true}`
			issued = opaque()
			if run(issued, raw) != 403 {
				t.Fatal("web not granted")
			}
			web = true
			issued = opaque()
			if run(issued, raw) != 200 {
				t.Fatal("permitted search")
			}
			currentRole = map[string]string{"admin": "user", "user": "admin"}[role]
			issued = opaque()
			if run(issued, raw) != 401 {
				t.Fatal("role changed")
			}
			currentRole = role
			path = "/automation/check"
			raw = ""
			for _, code := range []int{401, 503, 200} {
				next = code
				issued = opaque()
				if status := run(issued, raw); status != map[int]int{401: 401, 503: 503, 200: 204}[code] {
					t.Fatal(status)
				}
			}
			if calls != 2 {
				t.Fatal("unapproved usage")
			}
		})
	}
}
