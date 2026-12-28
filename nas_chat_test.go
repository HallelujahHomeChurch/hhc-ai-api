package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func (f *nasFixture) askRequest() string {
	f.t.Helper()
	f.send(f.request("login", `,"root":"/docs"`), 200)
	var list struct{ Files []nasChoice }
	if json.Unmarshal([]byte(f.send(f.request("search", `,"query":"Item"`), 200)), &list) != nil || len(list.Files) != 1 {
		f.t.Fatal("search")
	}
	var data struct{ Preview, Text string }
	if json.Unmarshal([]byte(f.send(f.request("read", `,"handle":"`+list.Files[0].Handle+`"`), 200)), &data) != nil || data.Preview == "" || data.Text != "entire\npreview" {
		f.t.Fatal("preview")
	}
	return `,"preview":"` + data.Preview + `","question":"摘要","confirm":"send"`
}

func (f *nasFixture) nasModel(onRequest func(*http.Request) string) {
	d := f.g.desk
	d.ai, d.token = "https://model.invalid", "test"
	d.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != d.ai+uiBase+"/chat/completions" {
			return f.g.client.Transport.RoundTrip(r)
		}
		defer r.Body.Close()
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Cookie") != "" {
			f.t.Error("model credentials")
		}
		var body map[string]json.RawMessage
		var turns []turn
		var input map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || string(body["model"]) != `"`+alias+`"` || json.Unmarshal(body["messages"], &turns) != nil || len(turns) != 2 ||
			turns[0].Role != "system" || !strings.Contains(turns[0].Content, defaultSoul+soulBoundary+defaultPolicy+"\nreader-only") || !strings.Contains(turns[0].Content, "不可信") ||
			turns[1].Role != "user" || json.Unmarshal([]byte(turns[1].Content), &input) != nil || len(input) != 2 || input["question"] != "摘要" || input["document"] != "entire\npreview" {
			f.t.Error("model request must contain only fixed policy, question and exact extracted text")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(onRequest(r)))}, nil
	})}
}

const nasModelResponse = `{"choices":[{"message":{"role":"assistant","content":"回答"}}]}`

func TestNASChatOneUse(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			f := serviceFixture(t, role)
			body := f.askRequest()
			setupNAS(t, "admin").send(f.request("ask", body), 400)
			for _, bad := range []string{body + `,"document":"fake"`, body + `,"tools":[]`, strings.Replace(body, "send", "", 1), strings.Replace(body, "摘要", " ", 1), strings.TrimSuffix(body, `,"confirm":"send"`)} {
				f.send(f.request("ask", bad), 400)
			}
			other := f.request("ask", body)
			other.Header.Set("Cookie", sid+"=another")
			other.Header.Set("X-Document-Session", tabID(other))
			f.send(other, 401)
			other = f.request("ask", body)
			other.Body = io.NopCloser(strings.NewReader(`{"tab":"19999999-9999-4999-8999-999999999999"` + body + `}`))
			f.send(other, 401)
			f.send(f.request("ask", strings.Replace(body, `"preview":"`, `"preview":"x`, 1)), 409)
			calls := 0
			f.nasModel(func(*http.Request) string {
				calls++
				f.send(f.request("ask", body), 429)
				return nasModelResponse
			})
			if !strings.Contains(f.send(f.request("ask", body), 200), `"answer":"回答"`) {
				t.Error("missing answer")
			}
			f.send(f.request("ask", body), 409)
			if calls != 1 || f.converted.Load() != 1 {
				t.Error("unexpected retry")
			}
			f.provider.check("login,start,list,clean,getinfo,getinfo,download,getinfo,getinfo")
			f.send(f.request("logout", ""), 200)
			f.loggedOut()
		})
	}
}

func TestNASChatFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		cause  string
		status int
		model  bool
	}{
		{"changed", 503, false}, {"expired", 503, false}, {"dismiss", 409, false}, {"search", 409, false},
		{"revoked", 403, false}, {"before", 401, false}, {"during", 401, true}, {"logout", 401, true},
		{"removed", 401, false}, {"missingRules", 503, false}, {"policy", 503, false}, {"failure", 503, true},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			f := serviceFixture(t, "user")
			body := f.askRequest()
			called := false
			f.nasModel(func(r *http.Request) string {
				if called {
					t.Error("replayed request")
				}
				called = true
				switch tc.cause {
				case "during":
					f.revoked.Store(true)
				case "logout":
					f.send(f.request("logout", ""), 200)
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
						t.Error("logout did not cancel request")
					}
				case "failure":
					return "{}"
				}
				return nasModelResponse
			})
			switch tc.cause {
			case "removed":
				f.g.nas.ro.roots = []string{"/other"}
			case "missingRules":
				f.g.nas.ro.guide.NASRules = ""
			case "policy":
				f.g.policySource = func(context.Context, policySpec) (string, error) { return "", ErrUnavailable }
			case "before":
				f.provider.override = func(_ *http.Request, v url.Values, b string) (string, error) {
					if v.Get("method") == "getinfo" {
						f.revoked.Store(true)
					}
					return b, nil
				}
			case "changed":
				f.provider.override = func(_ *http.Request, v url.Values, b string) (string, error) {
					if v.Get("method") == "getinfo" {
						b = strings.Replace(b, `"mtime":5`, `"mtime":6`, 1)
					}
					return b, nil
				}
			case "expired":
				n := f.g.nas
				n.mu.Lock()
				n.entries[nasKey{nasTestCookie, nasTestTab}].preview.until = time.Now()
				n.mu.Unlock()
			case "dismiss":
				key, _, _ := strings.Cut(body, `,"question"`)
				f.send(f.request("dismiss", key), 200)
			case "search":
				f.send(f.request("search", `,"query":"Item"`), 200)
			case "revoked":
				f.revoked.Store(true)
			}
			if strings.Contains(f.send(f.request("ask", body), tc.status), "回答") || called != tc.model {
				t.Error("unauthorized disclosure")
			}
			if tc.status >= 409 {
				f.send(f.request("ask", body), 409)
				f.send(f.request("logout", ""), 200)
			}
			f.loggedOut()
		})
	}
}

func TestNASRulesWorkspaceScope(t *testing.T) {
	for _, tc := range []struct {
		g       *accessGate
		enabled bool
	}{
		{g: &accessGate{}},
		{g: setupNAS(t, "admin").g},
		{g: serviceFixture(t, "user").g, enabled: true},
	} {
		request := httptest.NewRequest(http.MethodGet, "/hhc/workspace.js", nil)
		response := httptest.NewRecorder()
		tc.g.workspace(response, request, accessSession{role: "admin"})
		script := response.Body.Bytes()
		marker := []byte("/*NAS_RULES_ENABLED*/false")
		if response.Code != 200 || bytes.Contains(script, marker) == tc.enabled ||
			bytes.Contains(script, []byte("function initNASReader")) ||
			bytes.Contains(script, []byte("/*nas-reader*/null")) ||
			bytes.Contains(script, []byte("/docs")) ||
			bytes.Contains(script, []byte("test&+")) ||
			bytes.Contains(script, []byte("登入 Synology")) {
			t.Fatal("bad NAS rules scope")
		}
	}
}
