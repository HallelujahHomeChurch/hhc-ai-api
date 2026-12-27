package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSilentSession(t *testing.T) {
	const user = "22222222-2222-4222-8222-222222222222"
	for _, scenario := range []string{"renew", "logout", "signout", "switched", "role", "revoked", "local", "noSSO", "expired", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			v := accessSession{user: user + "@staff.invalid", role: "user", access: "first", localToken: "one", expiry: time.Now().Add(2 * time.Minute)}
			g := &accessGate{origin: uiOrigin, secret: opaque(), sessions: map[string]accessSession{"a": v, "b": v}}
			g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
			var exchanges atomic.Int32
			started, proceed := make(chan struct{}), make(chan struct{})
			var challenge string
			g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				var data string
				switch r.URL.String() {
				case accountBase + "/oauth/token":
					exchanges.Add(1)
					h := sha256.Sum256([]byte(r.FormValue("code_verifier")))
					if base64.RawURLEncoding.EncodeToString(h[:]) != challenge || r.FormValue("client_secret") != g.secret || r.FormValue("code") != "test" {
						t.Error("bad proof")
					}
					if scenario == "logout" || scenario == "signout" {
						close(started)
						<-proceed
					}
					if scenario == "unavailable" {
						return nil, ErrUnavailable
					}
					data = `{"access_token":"second","token_type":"Bearer","expires_in":1800}`
				case accountBase + "/me":
					id, role, perm := user, "user", "ai:webui:use"
					if r.Header.Get("Authorization") == "Bearer second" {
						switch scenario {
						case "switched":
							id = "33333333-3333-4333-8333-333333333333"
						case "role":
							role = "admin"
						case "revoked":
							perm = ""
						}
					}
					data = fmt.Sprintf(`{"id":%q,"roles":[%q],"permissions":[%q],"is_active":true}`, id, role, perm)
				case webuiLocal + "/api/v1/auths/signin":
					if scenario == "switched" || scenario == "revoked" || scenario == "role" {
						t.Error("unexpected local login")
					}
					data = fmt.Sprintf(`{"email":%q,"role":"user","token":"two"}`, v.user)
				case webuiLocal + "/api/v1/auths/":
					id := "local"
					if scenario == "local" && r.Header.Get("Authorization") == "Bearer two" {
						id = "different"
					}
					data = fmt.Sprintf(`{"email":%q,"role":"user","id":%q}`, v.user, id)
				default:
					t.Error("unexpected upstream")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
			})}
			visit := func(method, path, cookie, origin string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, nil)
				req.Host = "ai.alive.org.tw"
				req.AddCookie(chatCookie(cookie))
				if method == "POST" {
					req.Header.Set("Origin", origin)
					req.Header.Set("X-Document-Session", tabID(req))
					req.Header.Set("X-Document-Type", "renew")
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, req)
				return w
			}
			var wg sync.WaitGroup
			grants := make(chan string, 12)
			for range 12 {
				wg.Go(func() {
					w := visit("POST", "/hhc/check", "a", uiOrigin)
					var msg struct{ Authorize string }
					if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &msg) != nil {
						t.Error("check failed")
					}
					if msg.Authorize != "" {
						grants <- msg.Authorize
					}
				})
			}
			wg.Wait()
			if len(grants) != 1 {
				t.Fatal("parallel renewals")
			}
			u, err := url.Parse(<-grants)
			if err != nil || "https://"+u.Host+u.Path != accountBase+"/oauth/authorize" || u.Query().Get("prompt") != "none" || u.Query().Get("redirect_uri") != uiOrigin+loginPath {
				t.Fatal("bad challenge")
			}
			challenge = u.Query().Get("code_challenge")
			cb := loginPath + "?state=" + u.Query().Get("state") + "&code=test"
			if visit("GET", cb, "b", "").Code != 403 || visit("GET", cb+"&state=duplicate", "a", "").Code != 403 || exchanges.Load() != 0 {
				t.Fatal("state binding")
			}
			switch scenario {
			case "noSSO":
				cb = strings.Replace(cb, "code=test", "error=login_required", 1)
			case "expired":
				v.expiry = time.Now().Add(-time.Second)
				g.sessions["a"] = v
			}
			var finish *httptest.ResponseRecorder
			wg.Go(func() { finish = visit("GET", cb, "a", "") })
			if scenario == "logout" || scenario == "signout" {
				<-started
				path := "/hhc/logout"
				if scenario == "signout" {
					path = "/api/v1/auths/signout"
				}
				w := visit("POST", path, "a", uiOrigin)
				close(proceed)
				if w.Code >= 300 || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Value != signedOut {
					t.Fatal("logout")
				}
				if visit("GET", "/", signedOut, "").Code != 200 || visit("POST", "/hhc/resume", signedOut, "https://other.invalid").Code != 403 {
					t.Fatal("automatic re-entry")
				}
				resume := visit("POST", "/hhc/resume", signedOut, uiOrigin)
				if resume.Code != 204 || resume.Result().Cookies()[0].MaxAge >= 0 {
					t.Fatal("manual resume")
				}
			}
			wg.Wait()
			if len(finish.Result().Cookies()) != 0 || finish.Header().Get("Location") != "" || visit("GET", cb, "a", "").Code != 403 || exchanges.Load() > 1 {
				t.Fatal("callback replay or browser mutation")
			}
			nv, ok := g.sessions["a"]
			if scenario == "renew" {
				if !ok || nv.user != v.user || nv.role != v.role || nv.localToken != "two" || nv.access != "second" || !nv.expiry.After(v.expiry) || time.Until(nv.expiry) > 15*time.Minute || finish.Code != 204 {
					t.Fatal("failed to renew")
				}
				if visit("POST", "/hhc/check", "a", uiOrigin).Body.String() != "{}" {
					t.Fatal("premature renewal")
				}
			} else if ok {
				t.Fatal("unexpectedly active")
			}
			if g.sessions["b"] != v && scenario != "expired" || len(g.renewals) != 0 {
				t.Fatal("isolation or pending state")
			}
		})
	}
}
