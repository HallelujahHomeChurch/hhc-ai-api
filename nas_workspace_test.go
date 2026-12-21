package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const nasTestTab = "99999999-9999-4999-8999-999999999999"
const nasTestLogin = `,"account":"fake","password":"test&+","otp":"000000"`
const nasTestCookie = "fixture"

type nasFixture struct {
	t         *testing.T
	g         *accessGate
	provider  *fakeNAS
	revoked   atomic.Bool
	converted atomic.Int32
	onConvert func(*http.Request) string
}

func setupNAS(t *testing.T, role string) *nasFixture {
	const id = "22222222-2222-4222-8222-222222222222"
	const user = id + "@staff.invalid"
	f := &nasFixture{t: t, provider: &fakeNAS{t: t, loggedOut: make(chan struct{})}}
	v := accessSession{user: user, role: role, access: "synthetic", localToken: "local", expiry: time.Now().Add(5 * time.Minute)}
	f.g = &accessGate{origin: uiOrigin, nas: newNASWorkspace("/docs", f.provider), sessions: map[string]accessSession{nasTestCookie: v, "another": v}}
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.String() {
		case accountBase + "/me":
			permission := "ai:webui:use"
			if role == "admin" {
				permission = "ai:webui:admin"
			}
			if r.Header.Get("Authorization") != "Bearer synthetic" {
				t.Error("account bearer")
			}
			data = fmt.Sprintf(`{"is_active":%t,"id":"%s","permissions":["%s"]}`, !f.revoked.Load(), id, permission)
		case webuiLocal + "/api/v1/auths/":
			if r.Header.Get("Authorization") != "Bearer local" {
				t.Error("local bearer")
			}
			data = `{"email":"` + user + `","role":"user"}`
		case "http://127.0.0.1:8084/convert":
			defer r.Body.Close()
			var j job
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || json.NewDecoder(r.Body).Decode(&j) != nil || j.Kind != "pdf" || string(j.Data) != "%PDF-12" {
				t.Error("bad conversion")
			}
			f.converted.Add(1)
			data = `{"text":"entire\npreview"}`
			if f.onConvert != nil {
				data = f.onConvert(r)
			}
		default:
			t.Error("unexpected outbound request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	f.g.client = client
	f.g.desk = &desk{client: client, slots: make(chan struct{}, 1)}
	return f
}
func (f *nasFixture) request(op, extra string) *http.Request {
	r := httptest.NewRequest("POST", nasPrefix+op, strings.NewReader(`{"tab":"`+nasTestTab+`"`+extra+`}`))
	r.Host = strings.TrimPrefix(uiOrigin, "https://")
	r.AddCookie(&http.Cookie{Name: sid, Value: nasTestCookie})
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", uiOrigin)
	r.Header.Set("X-Document-Session", tabID(r))
	return r
}
func (f *nasFixture) send(r *http.Request, want int) string {
	f.t.Helper()
	w := httptest.NewRecorder()
	f.g.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
		f.t.Errorf("%s got %d, want %d", r.URL.Path, w.Code, want)
	}
	body := w.Body.String()
	if strings.Contains(body, "synthetic") || strings.Contains(body, "test&+") || strings.Contains(body, "/docs/") || want != 200 && strings.Contains(body, "preview") {
		f.t.Error("sensitive response")
	}
	return body
}
func (f *nasFixture) selectFile() string {
	f.t.Helper()
	f.send(f.request("login", nasTestLogin), 200)
	f.send(f.request("check", ""), 200)
	body := f.send(f.request("search", `,"query":"Item"`), 200)
	var out struct {
		Files   []nasChoice
		Expires int64
	}
	if json.Unmarshal([]byte(body), &out) != nil || len(out.Files) != 1 || out.Expires <= time.Now().Unix() || out.Expires > time.Now().Add(5*time.Minute).Unix() {
		f.t.Fatal("search response")
	}
	if f.converted.Load() != 0 {
		f.t.Fatal("implicit conversion")
	}
	f.provider.check("login,start,list,clean")
	return `,"handle":"` + out.Files[0].Handle + `"`
}
func (f *nasFixture) loggedOut() {
	f.t.Helper()
	select {
	case <-f.provider.loggedOut:
	case <-time.After(3 * time.Second):
		f.t.Fatal("DSM logout missing")
	}
}
func TestNASPersonalPreview(t *testing.T) {
	for _, tc := range []struct {
		mode, role string
		allowed    bool
	}{
		{"staff", "user", true}, {"staff", "admin", true}, {"bootstrap", "admin", true}, {"bootstrap", "user", false},
	} {
		t.Run(tc.mode+"/"+tc.role, func(t *testing.T) {
			f := setupNAS(t, tc.role)
			f.g.initial = tc.mode == "bootstrap"
			if !tc.allowed {
				f.send(f.request("login", nasTestLogin), 403)
				f.provider.check("")
				return
			}
			handle := f.selectFile()
			r := f.request("read", handle)
			r.Header.Set("Cookie", sid+"=another")
			r.Header.Set("X-Document-Session", tabID(r))
			f.send(r, 401)
			r = f.request("read", handle)
			r.Body = io.NopCloser(strings.NewReader(`{"tab":"19999999-9999-4999-8999-999999999999"` + handle + `}`))
			f.send(r, 401)
			body := f.send(f.request("read", handle), 200)
			if !strings.Contains(body, `"text":"entire\npreview"`) {
				t.Fatal("text")
			}
			f.send(f.request("read", handle), 503)
			if f.converted.Load() != 1 {
				t.Fatal("converter count")
			}
			f.send(f.request("logout", ""), 200)
			f.loggedOut()
			f.send(f.request("check", ""), 401)
			f.send(f.request("login", nasTestLogin), 401)
		})
	}
}

func TestNASRejectRequests(t *testing.T) {
	f := setupNAS(t, "user")
	for _, header := range []string{"Origin", "X-Document-Session", "Content-Encoding", "Cookie"} {
		r := f.request("login", nasTestLogin)
		val := "bad"
		if header == "Cookie" {
			val = sid + "=another"
		}
		r.Header.Add(header, val)
		f.send(r, 403)
	}
	for _, extra := range []string{nasTestLogin + `,"root":"/docs"`, nasTestLogin + `,"tab":"x"`, `,"account":null`, `,"password":"x","account":"a","active":true`} {
		f.send(f.request("login", extra), 400)
	}
	f.send(f.request("read", `,"path":"/docs/sub/Item.PDF"`), 400)
	f.send(f.request("search", `,"query":"a,b"`), 400)
	f.send(f.request("search?query=x", ""), 403)
	f.g.nas = nil
	f.send(f.request("login", nasTestLogin), 403)
	f.provider.check("")
}

func TestNASRevokeDuringConversion(t *testing.T) {
	for _, mode := range []string{"iam", "logout", "hhc", "switch", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			f := setupNAS(t, "user")
			handle := f.selectFile()
			f.onConvert = func(r *http.Request) string {
				switch mode {
				case "iam":
					f.revoked.Store(true)
				case "switch":
					f.g.mu.Lock()
					v := f.g.sessions[nasTestCookie]
					v.role = "admin"
					f.g.sessions[nasTestCookie] = v
					f.g.mu.Unlock()
				case "logout", "hhc":
					f.send(f.request("search", `,"query":"Item"`), 429)
					w := f.request("logout", "")
					if mode == "hhc" {
						w.URL.Path = "/hhc/logout"
					}
					f.send(w, 200)
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
						t.Error("conversion not canceled")
					}
				case "malformed":
					return `{"text":"preview","image":"data"}`
				}
				return `{"text":"preview"}`
			}
			if mode == "malformed" {
				f.send(f.request("read", handle), 503)
				f.send(f.request("logout", ""), 200)
			} else {
				f.send(f.request("read", handle), 401)
			}
			f.loggedOut()
		})
	}
}

func TestNASPendingLogout(t *testing.T) {
	f := setupNAS(t, "user")
	f.provider.override = func(r *http.Request, v url.Values, body string) (string, error) {
		if v.Get("method") == "login" {
			f.send(f.request("logout", ""), 200)
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
				t.Error("pending login not canceled")
			}
		}
		return body, nil
	}
	f.send(f.request("login", nasTestLogin), 401)
	f.loggedOut()
	f.send(f.request("login", nasTestLogin), 401)
	f.send(f.request("check", ""), 401)
}

func TestNASLimitsAndDefault(t *testing.T) {
	var g accessGate
	t.Setenv("NAS_FILES_ENABLED", "")
	if g.initNAS() != nil || g.nas != nil {
		t.Fatal("default activation")
	}
	t.Setenv("NAS_FILES_ENABLED", "true")
	t.Setenv("NAS_FILES_ROOT", "/docs")
	t.Setenv("NAS_FILES_RELAY_IP", "")
	g.desk = &desk{}
	if g.initNAS() == nil || g.nas != nil {
		t.Fatal("missing config")
	}
	f := setupNAS(t, "user")
	f.provider.override = func(*http.Request, url.Values, string) (string, error) { return `{"success":false}`, nil }
	for i := 0; i < 3; i++ {
		f.send(f.request("login", nasTestLogin), 401)
	}
	f.send(f.request("login", nasTestLogin), 429)
	f.provider.check("login,login,login")
}
