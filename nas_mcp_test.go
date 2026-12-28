package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNASMCPSession(t *testing.T) {
	f := serviceFixture(t, "user")
	f.send(f.request("login", `,"root":"/docs"`), 200)
	n := f.g.nas
	n.mu.Lock()
	s := n.entries[nasKey{nasTestCookie, nasTestTab}].session
	n.mu.Unlock()
	call := func(owner, name, value string, want bool) nasToolResult {
		t.Helper()
		out, err := s.nasTool(t.Context(), f.g.desk, owner, name, value)
		if (err == nil) != want || (!want && (out.Files != nil || out.Text != "")) {
			t.Fatal("unexpected NAS tool result", name)
		}
		return out
	}
	call("other", "nas_search", "Item", false)
	call(s.owner, "nas_search", "../Item", false)
	call(s.owner, "nas_read", "/docs/sub/Item.PDF", false)
	call(s.owner, "nas_ask", "Item", false)
	call(s.owner, "nas_login", "Item", false)
	f.provider.check("login")
	search := func() string {
		t.Helper()
		out := call(s.owner, "nas_search", " Item ", true)
		if len(out.Files) != 1 || out.Text != "" {
			t.Fatal("expected one file, no document")
		}
		file := out.Files[0]
		if file.Name != "sub/Item.PDF" || file.Modified != 5 || file.Size != 7 || file.Handle == "" {
			t.Fatal("unexpected choice")
		}
		return file.Handle
	}
	old, handle := search(), search()
	call(s.owner, "nas_read", old, false)
	call("other", "nas_read", handle, false)
	const searched = "login,start,list,clean,getinfo,start,list,clean,getinfo"
	f.provider.check(searched)
	out := call(s.owner, "nas_read", handle, true)
	if out.Text != "entire\npreview" || out.Files != nil {
		t.Fatal("unexpected extraction")
	}
	call(s.owner, "nas_read", handle, false)
	f.send(f.request("logout", ""), 200)
	f.loggedOut()
	call(s.owner, "nas_search", "Item", false)
	f.provider.check(searched + ",getinfo,download,getinfo,logout")
	if f.converted.Load() != 1 {
		t.Fatal("downloaded file must be converted once")
	}
}

func TestNASMCPNoFiles(t *testing.T) {
	f := serviceFixture(t, "admin")
	f.provider.override = func(_ *http.Request, form url.Values, body string) (string, error) {
		if form.Get("method") == "list" {
			return `{"success":true,"data":{"finished":true,"files":[]}}`, nil
		}
		return body, nil
	}
	f.send(f.request("login", `,"root":"/docs"`), 200)
	if body := f.send(f.request("search", `,"query":"Item"`), 200); !strings.Contains(body, `"files":[]`) {
		t.Fatal("empty result must remain an array")
	}
	f.send(f.request("logout", ""), 200)
	f.loggedOut()
	f.provider.check("login,start,list,clean,logout")
}

func TestNASMCPRevokeDuringRead(t *testing.T) {
	for _, mode := range []string{"permission", "logout"} {
		t.Run(mode, func(t *testing.T) {
			f := serviceFixture(t, "user")
			f.send(f.request("login", `,"root":"/docs"`), 200)
			var list nasToolResult
			if json.Unmarshal([]byte(f.send(f.request("search", `,"query":"Item"`), 200)), &list) != nil || len(list.Files) != 1 {
				t.Fatal("search failed")
			}
			f.onConvert = func(r *http.Request) string {
				f.send(f.request("search", `,"query":"Item"`), 429)
				if mode == "permission" {
					f.revoked.Store(true)
				} else {
					f.send(f.request("logout", ""), 200)
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
						t.Error("converter was not canceled")
					}
				}
				return `{"text":"withheld"}`
			}
			body := f.send(f.request("read", `,"handle":"`+list.Files[0].Handle+`"`), 401)
			if strings.Contains(body, "withheld") || f.converted.Load() != 1 {
				t.Fatal("unexpected disclosure or repeated conversion")
			}
			f.loggedOut()
			f.provider.check("login,start,list,clean,getinfo,getinfo,download,getinfo,logout")
		})
	}
}

func TestNASMCPRefusesPersonalSession(t *testing.T) {
	f := setupNAS(t, "admin")
	f.send(f.request("login", nasTestLogin), 200)
	n := f.g.nas
	n.mu.Lock()
	s := n.entries[nasKey{nasTestCookie, nasTestTab}].session
	n.mu.Unlock()
	if _, err := s.nasTool(t.Context(), f.g.desk, s.owner, "nas_search", "Item"); err == nil {
		t.Fatal("personal login cannot invoke the service account tool")
	}
	f.send(f.request("logout", ""), 200)
	f.loggedOut()
	f.provider.check("login,logout")
}
