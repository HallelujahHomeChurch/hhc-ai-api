package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNASROTwoStaff(t *testing.T) {
	f := serviceFixture(t, "user")
	const id = "33333333-3333-4333-8333-333333333333"
	v := f.g.sessions[nasTestCookie]
	v.user, v.access, v.localToken = id+"@staff.invalid", "second", "second-local"
	f.g.sessions["another"] = v
	iam := f.g.client.Transport
	f.g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case r.URL.String() == accountBase+"/me" && r.Header.Get("Authorization") == "Bearer second":
			body = `{"id":"` + id + `","is_active":true,"permissions":["ai:webui:use"]}`
		case r.URL.String() == webuiLocal+"/api/v1/auths/" && r.Header.Get("Authorization") == "Bearer second-local":
			body = `{"email":"` + v.user + `","role":"user"}`
		default:
			return iam.RoundTrip(r)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	// Same RO credential, tab ID, task ID and relative name, but distinct DSM sessions.
	f.g.nas.ro.roots = []string{"/docs", "/archive"}
	second := &fakeNAS{t: t, service: true, root: "/archive", sid: "synthetic-second", loggedOut: make(chan struct{})}
	second.override = func(_ *http.Request, form url.Values, body string) (string, error) {
		if form.Get("method") == "list" {
			// A stale result from the first root must be filtered before issuing handles.
			body = strings.Replace(body, `"files":[`, `"files":[`+nasFakeFile+",", 1)
		}
		return body, nil
	}
	firstLogin := true
	f.g.nas.tr = localIAM(func(r *http.Request) (*http.Response, error) {
		cookie := r.Header.Get("Cookie")
		if cookie == "" && firstLogin {
			firstLogin = false
			return f.provider.RoundTrip(r)
		}
		if cookie == "" || cookie == "id="+second.sid {
			return second.RoundTrip(r)
		}
		return f.provider.RoundTrip(r)
	})
	send := func(cookie, op, args string, want int) string {
		t.Helper()
		r := f.request(op, args)
		r.Header.Set("Cookie", sid+"="+cookie)
		r.Header.Set("X-Document-Session", tabID(r))
		return f.send(r, want)
	}
	selectFile := func(cookie, root string) string {
		t.Helper()
		send(cookie, "login", `,"root":"`+root+`"`, 200)
		var data struct{ Files []nasChoice }
		raw := send(cookie, "search", `,"query":"Item"`, 200)
		if json.Unmarshal([]byte(raw), &data) != nil || len(data.Files) != 1 || data.Files[0].Name != "sub/Item.PDF" || data.Files[0].Handle == "" {
			t.Fatal("expected a single selection in the chosen root")
		}
		return `,"handle":"` + data.Files[0].Handle + `"`
	}
	firstHandle := selectFile(nasTestCookie, "/docs")
	secondHandle := selectFile("another", "/archive")
	send(nasTestCookie, "read", secondHandle, 503)
	send("another", "read", firstHandle, 503)
	const searched = "login,start,list,clean,getinfo"
	f.provider.check(searched)
	second.check(searched)

	f.revoked.Store(true)
	send(nasTestCookie, "read", firstHandle, 403)
	f.loggedOut()
	f.provider.check(searched + ",logout")
	send("another", "check", "", 200)
	if !strings.Contains(send("another", "read", secondHandle, 200), "preview") || f.converted.Load() != 1 {
		t.Fatal("the other session must retain its own preview")
	}
	send("another", "logout", "", 200)
	select {
	case <-second.loggedOut:
	case <-time.After(3 * time.Second):
		t.Fatal("second DSM logout missing")
	}
	second.check(searched + ",getinfo,download,getinfo,logout")
}
