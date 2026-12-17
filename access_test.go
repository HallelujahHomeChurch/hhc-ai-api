package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type localIAM func(*http.Request) (*http.Response, error)

func (f localIAM) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAccountAccess(t *testing.T) {
	const host = "hhc-webui.fixture.ts.net"
	for _, tc := range []struct {
		permission         string
		bootstrap, allowed bool
		role               string
	}{
		{"ai:webui:admin", true, true, "admin"}, {"ai:webui:use", true, false, ""}, {"ai:webui:use", false, true, "user"}, {"cms:staff-assistant:use", false, false, ""}, {"*", false, false, ""},
	} {
		t.Run(tc.permission, func(t *testing.T) {
			active := true
			challenge := ""
			exchanges := 0
			g := &accessGate{origin: "https://" + host, secret: opaque(), initial: tc.bootstrap, sessions: map[string]accessSession{}}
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
					data = fmt.Sprintf(`{"role":%q,"email":%q}`, tc.role, r.Header.Get(trustedUser))
				case accountBase + "/me":
					if r.Header.Get("Authorization") != "Bearer synthetic" {
						t.Fatal("access")
					}
					data = fmt.Sprintf(`{"is_active":%t,"id":"22222222-2222-4222-8222-222222222222","permissions":[%q]}`, active, tc.permission)
				default:
					t.Fatal("not account")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
			})}
			g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !active || r.Header.Get(trustedRole) != tc.role || !strings.HasSuffix(r.Header.Get(trustedUser), "@staff.invalid") || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Error("forged or leaked identity")
				}
				w.WriteHeader(204)
			})
			visit := func(path string, c *http.Cookie) *httptest.ResponseRecorder {
				req := httptest.NewRequest("GET", path, nil)
				req.Host = host
				if c != nil {
					req.AddCookie(c)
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
			session := done.Result().Cookies()[0]
			if visit("/api", session).Code != 204 {
				t.Fatal("not admitted")
			}
			active = false
			if visit("/api", session).Code != 403 {
				t.Fatal("deactivation")
			}
			active = true
			if visit("/api", session).Code != 403 {
				t.Fatal("revoked session revived")
			}
		})
	}
}

func TestWebUIRejectsStaleAdministrator(t *testing.T) {
	g := accessGate{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"role":"admin","email":"fixture@staff.invalid"}`))}, nil
	})}}
	if g.syncRole(t.Context(), "fixture@staff.invalid", "user") {
		t.Fatal("stale administrator accepted")
	}
}

func TestWebUIOriginAndCSRF(t *testing.T) {
	g := accessGate{origin: "https://hhc-webui.fixture.ts.net"}
	for _, origin := range []string{"", "https://elsewhere.invalid"} {
		req := httptest.NewRequest("POST", "/api/chat/completions", nil)
		req.Host = "hhc-webui.fixture.ts.net"
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Error(w.Code)
		}
	}
}
