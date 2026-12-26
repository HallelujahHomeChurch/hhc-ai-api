package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const examplePublish = `{"name":"範例","action":"publish","content":"hello","description":"test","confirm":true}`

func publishFixture(body string) *http.Request {
	r := httptest.NewRequest("POST", "/hhc/skills/publish", strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sid, Value: "fixture"})
	r.Header.Set("Origin", uiOrigin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Document-Session", tabID(r))
	return r
}
func TestSharedBoundary(t *testing.T) {
	g := accessGate{origin: uiOrigin}
	for _, role := range []string{"user", ""} {
		w := httptest.NewRecorder()
		g.workspace(w, publishFixture(examplePublish), accessSession{role: role})
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	for _, bad := range []string{strings.Replace(examplePublish, "範例", "已下架 · x", 1), strings.Replace(examplePublish, "範例", "共用 · x", 1), strings.Replace(examplePublish, "true", "false", 1), strings.Replace(examplePublish, "publish", "retire", 1), strings.Replace(examplePublish, "hello", strings.Repeat("a", 32001), 1), strings.Replace(examplePublish, `"name"`, `"access_grants":[],"name"`, 1), strings.Replace(examplePublish, `"name"`, `"name":"a","name"`, 1)} {
		if _, ok := publishRequest(publishFixture(bad)); ok {
			t.Fatal("unsafe publication")
		}
	}
	r := publishFixture(examplePublish)
	r.Header.Add("X-Document-Session", "duplicate")
	if _, ok := publishRequest(r); ok {
		t.Fatal("unbound publish")
	}
	r = httptest.NewRequest("POST", skillsPath+"/create", strings.NewReader(`{"name":"test","id":"hhc-shared-foo","files":[{"path":"SKILL.md","content":"test"}]}`))
	r.Header.Set("Content-Type", "application/json")
	if skillRequest(r, true) {
		t.Fatal("reserved id")
	}
}
func publisherSetup(t *testing.T, owner http.RoundTripper) *agentFixture {
	a := agentSetup(t, "ai:webui:use", "ai:webui:admin")
	a.g.sessions["fixture"] = a.g.sessions["one"]
	identity := a.g.client.Transport
	a.g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(trustedUser) == sharedOwner {
			return owner.RoundTrip(r)
		}
		return identity.RoundTrip(r)
	})
	return a
}

func TestPublisherLogoutWhileQueued(t *testing.T) {
	a := publisherSetup(t, localIAM(func(*http.Request) (*http.Response, error) {
		t.Error("publisher used after logout")
		return nil, ErrUnavailable
	}))
	r := publishFixture(examplePublish)
	w := httptest.NewRecorder()
	v := a.g.session(r, false)
	reader, writer := io.Pipe()
	r.Body = reader
	done := make(chan struct{})
	a.g.seedMu.Lock()
	go func() {
		defer close(done)
		defer reader.Close()
		a.g.workspace(w, r, v)
	}()
	// Once the body is consumed the request cannot proceed past the lock.
	_, err := io.WriteString(writer, examplePublish)
	writer.Close()
	a.g.session(r, true)
	a.g.seedMu.Unlock()
	<-done
	if err != nil || w.Code != http.StatusForbidden {
		t.Fatal(err, w.Code)
	}
}

func TestPublisherDemotionBeforeWrite(t *testing.T) {
	var roles []string
	var a *agentFixture
	a = publisherSetup(t, localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/auths/signin" {
			t.Fatal("write after demotion")
		}
		role := r.Header.Get(trustedRole)
		roles = append(roles, role)
		a.role = "user"
		raw := `{"email":"` + sharedOwner + `","role":"` + role + `","token":"fixture"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	}))
	w := httptest.NewRecorder()
	r := publishFixture(examplePublish)
	a.g.workspace(w, r, a.g.session(r, false))
	if w.Code != http.StatusForbidden || !reflect.DeepEqual(roles, []string{"admin", "user"}) {
		t.Fatal(w.Code, roles)
	}
}

func TestPublisherFixedGrantAndCleanup(t *testing.T) {
	for _, fail := range []bool{false, true} {
		var roles []string
		g := publisherSetup(t, localIAM(func(r *http.Request) (*http.Response, error) {
			role := r.Header.Get(trustedRole)
			if r.Header.Get(trustedUser) != sharedOwner {
				t.Fatal("unexpected owner")
			}
			var result any
			switch r.URL.Path {
			case "/api/v1/auths/signin":
				roles = append(roles, role)
				result = map[string]string{"email": sharedOwner, "role": role, "token": "fixture-only"}
			case skillsPath + "/create":
				if fail {
					return nil, ErrUnavailable
				}
				var m map[string]any
				if json.NewDecoder(r.Body).Decode(&m) != nil || !sharedID.MatchString(m["id"].(string)) || role != "admin" || !reflect.DeepEqual(m["access_grants"], []any{map[string]any{"principal_type": "user", "principal_id": "*", "permission": "read"}}) {
					t.Fatal("unexpected grant")
				}
				result = m
			default:
				t.Fatal(r.URL.Path)
			}
			b, _ := json.Marshal(result)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		})).g
		w := httptest.NewRecorder()
		g.workspace(w, publishFixture(examplePublish), g.sessions["fixture"])
		if (w.Code == 200) == fail || !reflect.DeepEqual(roles, []string{"admin", "user"}) || strings.Contains(w.Body.String(), "fixture-only") {
			t.Fatal(w.Code, roles)
		}
	}
}

func TestRetireRevokesHistoryBeforeDeactivation(t *testing.T) {
	const id = "hhc-shared-abcdefghijklmnopqrstuvwx"
	for _, fail := range []bool{true, false} {
		r := publishFixture(`{"id":"` + id + `","version":"v1","action":"retire","confirm":true,"name":"範例","content":"hello"}`)
		ctx, cancel := context.WithCancel(r.Context())
		r = r.WithContext(ctx)
		revoked, updated := false, false
		g := publisherSetup(t, localIAM(func(req *http.Request) (*http.Response, error) {
			raw := ""
			switch req.URL.Path {
			case "/api/v1/auths/signin":
				raw = `{"email":"` + sharedOwner + `","role":"user","token":"fixture"}`
			case skillsPath + "/id/" + id:
				raw = `{"write_access":true,"is_active":true,"version_id":"v1"}`
			case skillsPath + "/id/" + id + "/access/update":
				if fail {
					return nil, ErrUnavailable
				}
				revoked = true
				cancel()
				raw = `{"id":"` + id + `","access_grants":[]}`
			case skillsPath + "/id/" + id + "/update":
				if !revoked || req.Context().Err() != nil {
					t.Fatal("unsafe retire")
				}
				updated = true
				raw = `{"id":"` + id + `","is_active":false,"access_grants":[],"version_id":"v2"}`
			default:
				t.Fatal(req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
		})).g
		w := httptest.NewRecorder()
		g.workspace(w, r, g.sessions["fixture"])
		cancel()
		if updated == fail || (w.Code == 200) == fail {
			t.Fatal(updated, w.Code)
		}
	}
}

func TestSharedOnlyCurrentVersion(t *testing.T) {
	const path = skillsPath + "/id/hhc-shared-abcdefghijklmnopqrstuvwx"
	for _, suffix := range []string{"", "?version_id=old", "/history", "/files/content", "/history/old"} {
		if skillRequest(httptest.NewRequest("GET", path+suffix, nil), true) != (suffix == "") {
			t.Fatal(suffix)
		}
	}
}
