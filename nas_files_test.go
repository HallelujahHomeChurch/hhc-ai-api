package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const nasFakeFile = `{"path":"/docs/sub/Item.PDF","isdir":false,"additional":{"mount_point_type":"","real_path":"/volume1/docs/sub/Item.PDF","size":7,"time":{"mtime":5}}}`
const nasFakeList = `{"success":true,"data":{"finished":true,"files":[` + nasFakeFile + `]}}`

type fakeNAS struct {
	root, sid string
	service   bool
	t         *testing.T
	methods   []string
	override  func(*http.Request, url.Values, string) (string, error)
	loggedOut chan struct{}
}

func (f *fakeNAS) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != "https://nas-files.internal:15444/webapi/entry.cgi" || req.Method != "POST" || req.GetBody != nil || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.Context().Err() != nil {
		f.t.Error("bad request")
	}
	defer req.Body.Close()
	if req.ParseForm() != nil {
		f.t.Error("form")
	}
	root, sid := cmp.Or(f.root, "/docs"), cmp.Or(f.sid, "synthetic")
	v := req.PostForm
	method := v.Get("method")
	f.methods = append(f.methods, method)
	if method != "login" && req.Header.Get("Cookie") != "id="+sid {
		f.t.Error("session")
	}
	api := "SYNO.FileStation.Search"
	version := "2"
	body := `{"success":true}`
	switch method {
	case "login", "logout":
		api = "SYNO.API.Auth"
		version = "6"
		app, account, otp := nasApp, "fake", "000000"
		if f.service {
			app, account, otp = "FileStation", "svc-hhc-ai-ro", ""
		}
		if v.Get("session") != app {
			f.t.Error("app")
		}
		if method == "login" {
			if req.Header.Get("Cookie") != "" || v.Get("format") != "sid" || v.Get("account") != account || v.Get("passwd") != "test&+" || v.Get("otp_code") != otp {
				f.t.Error("auth")
			}
			body = `{"success":true,"data":{"sid":"` + sid + `"}}`
		} else if f.loggedOut != nil {
			close(f.loggedOut)
		}
	case "start":
		if v.Get("folder_path") != `["`+root+`"]` || v.Get("recursive") != "true" || v.Get("pattern") != `"Item"` || v.Get("filetype") != `"file"` {
			f.t.Error("search parameters")
		}
		body = `{"success":true,"data":{"taskid":"one"}}`
	case "list", "stop", "clean":
		if v.Get("taskid") != `"one"` {
			f.t.Error("task")
		}
		if method == "list" {
			body = strings.ReplaceAll(nasFakeList, "/docs/", root+"/")
			if f.service {
				body = strings.ReplaceAll(body, `"mount_point_type":"",`, "")
			}
		}
	case "getinfo", "download":
		if v.Get("path") != `["`+root+`/sub/Item.PDF"]` {
			f.t.Error("path")
		}
		api = "SYNO.FileStation.List"
		body = strings.ReplaceAll(nasFakeList, "/docs/", root+"/")
		if method == "download" {
			api = "SYNO.FileStation.Download"
			body = "%PDF-12"
		}
	default:
		f.t.Error("unexpected method")
	}
	if v.Get("api") != api || v.Get("version") != version {
		f.t.Error("protocol")
	}
	if f.service && (method == "list" || method == "getinfo") && v.Get("additional") != `["real_path","size","time","mount_point_type"]` {
		f.t.Error("fields")
	}
	if f.override != nil {
		var err error
		body, err = f.override(req, v, body)
		if err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func (f *fakeNAS) login(active func(context.Context) bool) *nasSession {
	if active == nil {
		active = func(context.Context) bool { return true }
	}
	s, err := loginNAS(f.t.Context(), f, "/docs", "tab", "fake", "test&+", "000000", time.Now().Add(time.Minute), active)
	if err != nil {
		f.t.Fatal("login")
	}
	f.t.Cleanup(func() { s.close() })
	return s
}
func (f *fakeNAS) check(want string) {
	f.t.Helper()
	if got := strings.Join(f.methods, ","); got != want {
		f.t.Fatalf("got %s want %s", got, want)
	}
}
func TestNASSelection(t *testing.T) {
	f := &fakeNAS{t: t}
	s := f.login(nil)
	ctx := t.Context()
	for _, q := range []string{"", "..", "*", "/docs", "a?", "a\nb", "a\\b", "%2f"} {
		if _, err := s.search(ctx, "tab", q); err == nil {
			t.Fatal("query accepted")
		}
	}
	if _, err := s.search(ctx, "foreign", "Item"); err == nil {
		t.Fatal("wrong owner")
	}
	choices, err := s.search(ctx, "tab", "Item")
	if err != nil || len(choices) != 1 || choices[0].Name != "sub/Item.PDF" || choices[0].Modified != 5 || choices[0].Size != 7 {
		t.Fatal("choices")
	}
	h := choices[0].Handle
	if _, err = s.read(ctx, "foreign", h); err == nil {
		t.Fatal("wrong owner")
	}
	if _, err = s.read(ctx, "tab", "/docs/sub/Item.PDF"); err == nil {
		t.Fatal("raw path")
	}
	f.check("login,start,list,clean")
	j, err := s.read(ctx, "tab", h)
	if err != nil || j.Kind != "pdf" || string(j.Data) != "%PDF-12" {
		t.Fatal("read")
	}
	if _, err = s.read(ctx, "tab", h); err == nil {
		t.Fatal("replay")
	}
	if s.close() != nil || s.close() != nil || s.sid != "" || s.files != nil {
		t.Fatal("cleanup")
	}
	if _, err = s.search(ctx, "tab", "Item"); err == nil {
		t.Fatal("closed")
	}
	f.check("login,start,list,clean,getinfo,download,getinfo,logout")
}

func TestNASReadRejected(t *testing.T) {
	for _, bad := range []string{"before", "after", "larger", "short", "signature", "revoked", "during", "ambiguous"} {
		t.Run(bad, func(t *testing.T) {
			ctx := t.Context()
			var active atomic.Bool
			active.Store(true)
			info := 0
			f := &fakeNAS{t: t, override: func(_ *http.Request, v url.Values, body string) (string, error) {
				switch v.Get("method") {
				case "getinfo":
					info++
					if (bad == "before" && info == 1) || (bad == "after" && info == 2) {
						body = strings.Replace(body, "mtime\":5", "mtime\":7", 1)
					}
				case "download":
					switch bad {
					case "during":
						active.Store(false)
					case "larger":
						body += "X"
					case "short":
						body = body[:5]
					case "signature":
						body = "garbage"
					case "ambiguous":
						return "", errors.New("sensitive")
					}
				}
				return body, nil
			}}
			s := f.login(func(context.Context) bool { return active.Load() })
			hits, err := s.search(ctx, "tab", "Item")
			if err != nil || len(hits) != 1 {
				t.Fatal("search")
			}
			if bad == "revoked" {
				active.Store(false)
			}
			j, err := s.read(ctx, "tab", hits[0].Handle)
			if err != ErrUnavailable || len(j.Data) != 0 {
				t.Fatal("unexpected data or error")
			}
			if _, err = s.read(ctx, "tab", hits[0].Handle); err == nil {
				t.Fatal("replayed")
			}
			s.close()
			want := "login,start,list,clean"
			if bad != "revoked" {
				want += ",getinfo"
				if bad != "before" {
					want += ",download"
				}
			}
			if bad == "after" {
				want += ",getinfo"
			}
			f.check(want + ",logout")
		})
	}
}

func TestNASCancelAndCleanup(t *testing.T) {
	for _, bad := range []string{"cancel", "clean", "start", "malformed"} {
		t.Run(bad, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := &fakeNAS{t: t, override: func(_ *http.Request, v url.Values, body string) (string, error) {
				m := v.Get("method")
				if m == bad {
					return "", errors.New("sensitive")
				}
				if m == "list" {
					if bad == "cancel" {
						cancel()
						return "", ctx.Err()
					}
					if bad == "malformed" {
						return `{"success":false,"success":true}`, nil
					}
				}
				return body, nil
			}}
			s := f.login(nil)
			if hits, err := s.search(ctx, "tab", "Item"); hits != nil || err != ErrUnavailable {
				t.Fatal("search")
			}
			s.close()
			switch bad {
			case "start":
				f.check("login,start,logout")
			case "clean":
				f.check("login,start,list,clean,logout")
			default:
				f.check("login,start,list,stop,clean,logout")
			}
		})
	}
}

func TestNASExpiryAndRoot(t *testing.T) {
	f := &fakeNAS{t: t, loggedOut: make(chan struct{})}
	active := func(context.Context) bool { return true }
	for _, root := range []string{"/", "/docs/../other", "/docs/", "docs", "/docs/*", "/docs/.hidden"} {
		if _, err := loginNAS(t.Context(), f, root, "tab", "fake", "test&+", "000000", time.Now().Add(time.Minute), active); err == nil {
			t.Fatal("unsafe root")
		}
	}
	s, err := loginNAS(t.Context(), f, "/docs", "tab", "fake", "test&+", "000000", time.Now().Add(150*time.Millisecond), active)
	if err != nil {
		t.Fatal("login")
	}
	select {
	case <-f.loggedOut:
	case <-time.After(2 * time.Second):
		t.Fatal("no auto logout")
	}
	s.close()
	f.check("login,logout")
}

func TestNASFilter(t *testing.T) {
	f := &fakeNAS{t: t, override: func(_ *http.Request, v url.Values, body string) (string, error) {
		if v.Get("method") == "list" {
			var items []string
			for before, after := range map[string]string{"/docs/": "/docs2/", "/sub/": "/../", "/volume1/": "/other/", ".PDF": ".exe", "false": "true", "size\":7": "size\":99999999", "mtime\":5": "mtime\":0"} {
				items = append(items, strings.ReplaceAll(nasFakeFile, before, after))
			}
			body = strings.Replace(body, nasFakeFile, strings.Join(items, ","), 1)
		}
		return body, nil
	}}
	s := f.login(nil)
	if hits, err := s.search(t.Context(), "tab", "Item"); err != nil || len(hits) != 0 {
		t.Fatal("unexpected choice")
	}
}

func TestNASCloseCancelsDownload(t *testing.T) {
	started := make(chan struct{})
	f := &fakeNAS{t: t, override: func(r *http.Request, v url.Values, body string) (string, error) {
		if v.Get("method") == "download" {
			close(started)
			<-r.Context().Done()
			return "", r.Context().Err()
		}
		return body, nil
	}}
	s := f.login(nil)
	hits, err := s.search(t.Context(), "tab", "Item")
	if err != nil || len(hits) != 1 {
		t.Fatal("search")
	}
	done := make(chan error, 1)
	go func() { _, err := s.read(t.Context(), "tab", hits[0].Handle); done <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	if _, err := s.search(t.Context(), "tab", "Item"); err == nil {
		t.Fatal("overlapping request")
	}
	if s.close() != nil || <-done != ErrUnavailable {
		t.Fatal("revocation")
	}
	f.check("login,start,list,clean,getinfo,download,logout")
}

func TestNASLoginRejected(t *testing.T) {
	for _, body := range []string{`{"success":false}`, `{"success":true,"data":{"sid":"bad;cookie"}}`, `{"success":true,"data":{"sid":"missing"}`} {
		f := &fakeNAS{t: t, override: func(*http.Request, url.Values, string) (string, error) { return body, nil }}
		if s, err := loginNAS(t.Context(), f, "/docs", "tab", "fake", "test&+", "000000", time.Now().Add(time.Minute), func(context.Context) bool { return true }); s != nil || err != ErrUnavailable {
			t.Fatal("login")
		}
		f.check("login")
	}
}
