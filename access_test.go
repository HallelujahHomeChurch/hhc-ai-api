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

type localIAM func(*http.Request) (*http.Response, error)

func (f localIAM) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAccountAccess(t *testing.T) {
	const host = "ai.alive.org.tw"
	for _, tc := range []struct {
		accountRole, permission string
		bootstrap, allowed      bool
		role                    string
	}{
		{"admin", "", true, true, "user"},
		{"admin", "ai:webui:use", false, true, "user"},
		{"user", "ai:webui:use", true, false, ""},
		{"user", "ai:webui:use", false, true, "user"},
		{"user", "ai:webui:admin", false, false, ""},
		{"", "ai:webui:admin", true, false, ""},
		{"user", "cms:staff-assistant:use", false, false, ""},
		{"Admin", "*", false, false, ""},
	} {
		t.Run(tc.accountRole+"-"+tc.permission, func(t *testing.T) {
			active := true
			stale := false
			challenge := ""
			exchanges := 0
			g := &accessGate{origin: "https://" + host, secret: opaque(), initial: tc.bootstrap, seeded: true, sessions: map[string]accessSession{}}
			g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				var data string
				switch r.URL.String() {
				case accountBase + "/oauth/token":
					exchanges++
					hash := sha256.Sum256([]byte(r.FormValue("code_verifier")))
					if r.FormValue("client_secret") != g.secret || r.FormValue("client_id") != "hhc-webui" || r.FormValue("redirect_uri") != g.origin+loginPath || challenge != base64.RawURLEncoding.EncodeToString(hash[:]) {
						t.Fatal("invalid code flow")
					}
					data = `{"access_token":"synthetic","expires_in":300,"token_type":"Bearer"}`
				case webuiLocal + "/api/v1/auths/signin":
					if r.Method != "POST" || r.Header.Get("Authorization") != "" || r.Header.Get(trustedRole) != tc.role || !tc.allowed {
						t.Fatal("invalid trusted login")
					}
					data = fmt.Sprintf(`{"role":%q,"email":%q,"token":"local"}`, tc.role, r.Header.Get(trustedUser))
				case webuiLocal + "/api/v1/auths/":
					if r.Header.Get("Authorization") == "Bearer previous-account" {
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"role":"user","email":"other@staff.invalid"}`))}, nil
					}
					if r.Header.Get("Authorization") != "Bearer local" && r.Header.Get("Authorization") != "Bearer refreshed" {
						t.Fatal("missing local session")
					}
					role := tc.role
					if stale {
						role = "admin"
					}
					data = fmt.Sprintf(`{"role":%q,"email":%q}`, role, r.Header.Get(trustedUser))
				case accountBase + "/me":
					if r.Header.Get("Authorization") != "Bearer synthetic" {
						t.Fatal("access")
					}
					data = fmt.Sprintf(`{"is_active":%t,"id":"22222222-2222-4222-8222-222222222222","permissions":[%q],"roles":[%q]}`, active, tc.permission, tc.accountRole)
				default:
					t.Fatal("not account")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
			})}
			g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !active || r.Header.Get("X-Document-Session") != "" || r.Header.Get(trustedRole) != tc.role || !strings.HasSuffix(r.Header.Get(trustedUser), "@staff.invalid") || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer local" {
					t.Error("forged or leaked identity")
				}
				if r.URL.Path == "/api/chat/completions" {
					var body struct{ Messages []turn }
					if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) < 1 || body.Messages[0] != (turn{"system", defaultSoul + soulBoundary + defaultPolicy}) {
						t.Error("missing shared persona or global policy")
					}
				}
				w.WriteHeader(204)
			})
			visit := func(path string, c *http.Cookie) *httptest.ResponseRecorder {
				req := httptest.NewRequest("GET", path, nil)
				req.Host = host
				if c != nil {
					req.AddCookie(c)
					req.AddCookie(&http.Cookie{Name: "token", Value: "previous-account"})
					if path == "/api/stale" {
						req.Header.Set("Authorization", "Bearer previous-account")
					}
				}
				req.Header.Set(trustedRole, "forged")
				req.Header.Set(trustedUser, "spoof")
				w := httptest.NewRecorder()
				g.ServeHTTP(w, req)
				return w
			}
			if visit("/api", nil).Code != 403 {
				t.Fatal("no login")
			}
			start := visit("/", nil)
			u, _ := url.Parse(start.Header().Get("Location"))
			challenge = u.Query().Get("code_challenge")
			if challenge == "" || u.Query().Get("code_challenge_method") != "S256" {
				t.Fatal("no PKCE")
			}
			cb := loginPath + "?code=test&state=" + u.Query().Get("state")
			c := start.Result().Cookies()[0]
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatal("unsafe cookie")
			}
			done := visit(cb, c)
			if (done.Code == 303) != tc.allowed || visit(cb, c).Code != 403 || exchanges != 1 {
				t.Fatal("authorization or replay")
			}
			if !tc.allowed {
				return
			}
			checkReset := func(w *httptest.ResponseRecorder) {
				t.Helper()
				resets := w.Header().Values("Clear-Site-Data")
				if len(resets) != 1 || resets[0] != `"storage"` || w.Header().Get("Cache-Control") != "private, no-store" {
					t.Fatal("keep storage isolation without a blocking HTTP cache purge")
				}
			}
			checkReset(done)
			session := done.Result().Cookies()[0]
			expected := "user"
			if tc.accountRole == "admin" {
				expected = "admin"
			}
			if g.sessions[session.Value].role != expected {
				t.Fatal("wrong HHC role")
			}
			if visit(cb, session).Code != 403 || visit("/api", session).Code != 204 || exchanges != 1 {
				t.Fatal("old callback consumed an authenticated session")
			}
			if visit("/api/stale", session).Code != 403 || visit("/api", session).Code != 204 {
				t.Fatal("not admitted")
			}
			if visit("/api/v1/auths/signout", session).Code != 403 || visit("/api", session).Code != 204 {
				t.Error("GET signout revoked a valid session")
			}
			write := func(path, bearer string) int {
				req := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"hhc-chat","messages":[{"role":"user","content":"hello"}],"chat_id":"temporary:fixture"}`))
				req.Host = host
				req.AddCookie(session)
				req.Header.Set("Origin", g.origin)
				if bearer != "" {
					req.Header.Set("Authorization", "Bearer "+bearer)
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, req)
				return w.Code
			}
			for _, path := range []string{"/api/chat/completions", "/api/v1/auths/signout"} {
				if write(path, "previous-account") != 403 || write(path, "") != 403 || visit("/api", session).Code != 204 {
					t.Fatal("stale write reached current session")
				}
			}
			if write("/api/chat/completions", "local") != 204 {
				t.Fatal("same account write failed")
			}
			if write("/api/chat/completions", "refreshed") != 204 || !blockedManagement("OPTIONS", "/api/v1/auths/signout") {
				t.Fatal("refresh or preflight policy")
			}
			browser := func(path, origin string, headers ...string) *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"hhc-chat","messages":[{"role":"user","content":"test"}],"chat_id":"temporary:fixture"}`))
				req.Host = host
				req.AddCookie(session)
				req.Header.Set("Origin", origin)
				for _, h := range headers {
					if h == "tab" {
						h = tabID(req)
					}
					if h == "previous-account" {
						req.Header.Set("Authorization", "Bearer "+h)
						continue
					}
					req.Header.Add("X-Document-Session", h)
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, req)
				return w
			}
			refresh := "/api/v1/auths/sessions/refresh/browser"
			for _, path := range []string{refresh, "/api/v1/auths/sessions/activity", "/api/chat/completions"} {
				for _, headers := range [][]string{nil, {"stale"}, {"tab", "tab"}, {"tab", "previous-account"}} {
					if browser(path, g.origin, headers...).Code != 403 {
						t.Fatal("accepted mismatched session", path)
					}
				}
				if browser(path, "https://other.invalid", "tab").Code != 403 {
					t.Fatal("cross-origin")
				}
			}
			for _, path := range []string{refresh + "?x", refresh + "/", "/api/v1/auths/sessions/refresh", "/api/v1/auths/signin"} {
				if browser(path, g.origin, "tab").Code != 403 {
					t.Fatal("auth route", path)
				}
			}
			want := fmt.Sprintf("{\"expires_at\":%d}\n", g.sessions[session.Value].expiry.Unix())
			if w := browser(refresh, g.origin, "tab"); w.Code != 200 || w.Body.String() != want || len(w.Result().Cookies()) != 0 {
				t.Fatal("browser expiry disclosure or rotation")
			}
			if browser("/api/v1/auths/sessions/activity", g.origin, "tab").Code != 204 || browser("/api/chat/completions", g.origin, "tab").Code != 204 {
				t.Fatal("bound browser action")
			}
			for _, key := range []string{"", "stale", "bound"} {
				req := httptest.NewRequest("GET", pollingPath+"?EIO=4&transport=polling", nil)
				req.Host = host
				req.AddCookie(session)
				want := 403
				if key == "bound" {
					key = tabID(req)
					want = 204
				}
				if key != "" {
					req.Header.Set("X-Document-Session", key)
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, req)
				if w.Code != want {
					t.Fatal("reconnect binding", w.Code)
				}
			}
			original := session
			other := httptest.NewRecorder()
			lookup := httptest.NewRequest("GET", "/", nil)
			lookup.AddCookie(original)
			if !g.store(other, g.session(lookup, false)) {
				t.Fatal("second session")
			}
			session = other.Result().Cookies()[0]
			logout := browser("/api/v1/auths/signout", g.origin, "tab")
			checkReset(logout)
			if logout.Code != 204 || visit("/api", session).Code != 403 || visit("/api", original).Code != 204 {
				t.Fatal("logout did not revoke exactly one session")
			}
			session = original
			duplicate := httptest.NewRecorder()
			if !g.store(duplicate, g.session(lookup, false)) {
				t.Fatal("new session")
			}
			session = duplicate.Result().Cookies()[0]
			signout := browser("/hhc/logout", g.origin, "tab")
			checkReset(signout)
			if signout.Code != 200 || visit("/api", session).Code != 403 {
				t.Fatal("workspace logout")
			}
			session = original
			if visit("/openai/config", session).Code != 403 {
				t.Fatal("local configuration exposed")
			}
			if tc.role == "user" {
				stale = true
			} else {
				active = false
			}
			if visit("/api", session).Code != 403 {
				t.Fatal("deactivation")
			}
			active = true
			stale = false
			if visit("/api", session).Code != 403 {
				t.Fatal("revoked session revived")
			}
		})
	}
}

func TestWebUIRejectsStaleAdministrator(t *testing.T) {
	g := accessGate{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"role":"admin","email":"fixture@staff.invalid","token":"stale"}`))}, nil
	})}}
	if g.syncRole(t.Context(), "fixture@staff.invalid", "user") != "" {
		t.Fatal("stale administrator accepted")
	}
}

func TestWebUIOriginAndCSRF(t *testing.T) {
	g := accessGate{origin: "https://ai.alive.org.tw"}
	for _, origin := range []string{"", "https://elsewhere.invalid"} {
		req := httptest.NewRequest("POST", "/api/chat/completions", nil)
		req.Host = "ai.alive.org.tw"
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Error(w.Code)
		}
	}
}

func TestBridgeOnlyInjectsServerCredentialOnPrivateRoutes(t *testing.T) {
	token := opaque()
	calls := 0
	h := new(accessGate).chatBridge("https://hhc-ai-api.internal.test.region.azurecontainerapps.io", token, localIAM(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Cookie") != "" || r.URL.Path != uiBase+"/models" {
			t.Fatal("wrong bridge destination")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Test": {token}}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	for _, path := range []string{"/models", "/models?override=true", "/config", "/chat/completions", "/../models"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = "127.0.0.1:8082"
		req.Header.Set("Authorization", "Bearer local-only")
		req.Header.Set("Cookie", "token=fixture")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if (w.Code == 200) != (path == "/models") || strings.Contains(fmt.Sprint(w.Header(), w.Body.String()), token) {
			t.Fatal("unsafe bridge")
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestBridgeNativeEmbedding(t *testing.T) {
	token := opaque()
	bridge := new(accessGate).chatBridge("https://hhc-ai-api.internal.test.region.azurecontainerapps.io", token, localIAM(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != uiBase+"/embeddings" || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Cookie") != "" || string(body) != `{"model":"text-embedding-3-small","input":["fixture"]}` {
			t.Fatal("embedding bridge boundary")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	r := httptest.NewRequest("POST", "/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":["fixture"]}`))
	r.Host = "127.0.0.1:8082"
	r.Header.Set("Cookie", "fixture")
	w := httptest.NewRecorder()
	bridge.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("embedding bridge")
	}
}

func TestLocalProvisioningAndProviderSettingsAreClosed(t *testing.T) {
	for _, p := range []string{"/api/v1/files/", "/api/v1/files/test/data/content/update", "/api/v1/knowledge/create", "/api/v1/auths/add", "/api/v1/auths/signin", "/api/v1/auths/signup", "/api/v1/auths/admin/config", "/api/v1/users/x/update/role", "/api/v1/auths/update/password", "/api/v1/tether", "/openai/config/update", "/api/v1/configs/import"} {
		if !blockedManagement("POST", p) {
			t.Error(p)
		}
	}
	for _, p := range []string{"/api/v1/auths/signout", "/api/chat/completions"} {
		if blockedManagement("POST", p) {
			t.Error(p)
		}
	}
}

func TestCallbackChallengeConsumedOnce(t *testing.T) {
	var attempts atomic.Int32
	g := accessGate{sessions: map[string]accessSession{}, client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}}
	init := httptest.NewRecorder()
	if !g.store(init, accessSession{state: "abc", verifier: opaque(), expiry: time.Now().Add(time.Minute)}) {
		t.Fatal("cannot initialize")
	}
	c := init.Result().Cookies()[0]
	replay := func(suffix string) {
		req := httptest.NewRequest("GET", loginPath+"?code=fixture&state=abc"+suffix, nil)
		req.AddCookie(c)
		if g.callback(httptest.NewRecorder(), req) {
			t.Error("unexpected grant")
		}
	}
	replay("&error=%ZZ")
	if attempts.Load() != 0 {
		t.Fatal("malformed callback consumed login challenge")
	}
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() { replay("") })
	}
	workers.Wait()
	if attempts.Load() != 1 {
		t.Fatal("wrong exchange count", attempts.Load())
	}
}
