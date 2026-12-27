package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const savedID = "871d1530-22bf-4581-865d-c344df83ec94"
const fixtureTurn = `{"model":"hhc-chat","session_id":"client_123","parent_id":null,"user_message":{"id":"29589e4b-83eb-47c8-8fbc-bda81450e64a","parentId":null,"content":"同工測試","role":"user","user":{"name":"do-not-store"}},"id":"c4825ae1-8409-4cbc-a48d-959916440811","message_ids":[{"message_id":"c4825ae1-8409-4cbc-a48d-959916440811","model_id":"hhc-chat"}],"stream":true}`

func TestPrivateChatTurns(t *testing.T) {
	check := func(body string, owns historyAccess, ok bool) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(body))
		if filterChat(r, defaultPolicy, owns) != ok {
			t.Fatal("unexpected chat admission")
		}
		if !ok {
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || strings.Contains(string(raw), "do-not-store") || len(m["messages"].([]any)) != 1 || m["messages"].([]any)[0].(map[string]any)["content"] != defaultPolicy {
			t.Fatal("policy or identity leak")
		}
		if m["chat_id"] == nil && m["background_tasks"].(map[string]any)["title_generation"] != false {
			t.Fatal("paid title")
		}
	}
	own := func(id string) bool { return id == savedID }
	check(fixtureTurn, nil, false)
	check(fixtureTurn, own, true)
	next := strings.ReplaceAll(fixtureTurn, "null", `"460711b8-78b8-4b1d-87d0-fc5ff67eb82b"`)
	next = `{"chat_id":"` + savedID + `",` + next[1:]
	check(next, own, true)
	check(next, func(string) bool { return false }, false)
	for _, ex := range []string{`"tool_ids":["x"]`, `"messages":[{"role":"system","content":"inject"}]`, `"files":[{}]`, `"chat_id":"other"`, `"folder_id":"x"`, `"regeneration_message_id":"x"`, `"skill_ids":["hhc-shared-global-rules"]`} {
		check("{"+ex+","+fixtureTurn[1:], own, false)
	}
	for _, v := range []string{"/nas private", "<$hhc-shared-nas-rules>", " "} {
		check(strings.Replace(fixtureTurn, "同工測試", v, 1), own, false)
	}
}
func TestHistoryOwnership(t *testing.T) {
	for _, role := range []string{"admin", "user"} {
		v := accessSession{user: "a@staff.invalid", role: role, localToken: "test"}
		row := `{"id":"` + savedID + `","user_id":"own"}`
		g := &accessGate{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != webuiLocal+historyPath+savedID || r.Header.Get(trustedRole) != "user" || r.Header.Get(trustedUser) != v.user || r.Header.Get("Authorization") != "Bearer test" {
				t.Fatal("unexpected identity")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(row))}, nil
		})}}
		owns := g.historyAccess(httptest.NewRequest("GET", "/", nil), v, "own")
		for _, tc := range []struct {
			method, path, body string
			ok                 bool
		}{
			{"GET", "list?page=1", "", true}, {"GET", savedID, "", true}, {"GET", "search?text=x", "", true}, {"GET", "all/db", "", false}, {"GET", "share/" + savedID, "", false},
			{"POST", savedID, `{"chat":{"title":"紀錄"}}`, true}, {"POST", savedID, `{"chat":{"title":"x","history":{}}}`, false},
			{"POST", savedID + "/share", "", false}, {"POST", savedID + "/archive", "", true}, {"POST", "new", "", false}, {"DELETE", savedID, "", true}, {"DELETE", "", "", false},
		} {
			r := httptest.NewRequest(tc.method, historyPath+tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			if historyRequest(r, nil) || historyRequest(r, owns) != tc.ok {
				t.Fatal(tc.path)
			}
		}
		for _, row = range []string{`{"id":"` + savedID + `","user_id":"other"}`, `{"id":"` + savedID + `","user_id":"own","share_id":"x"}`, `{}`} {
			if owns(savedID) {
				t.Fatal("other or shared transcript")
			}
		}
	}
}
func TestHistoryPolling(t *testing.T) {
	for _, entry := range []string{`420["events:chat",{"chat_id":"` + savedID + `","data":{"type":"join"}}]`, `42["events:chat",{"chat_id":"` + savedID + `","data":{"type":"typing","data":{"typing":true}}}]`} {
		if !chatRoomPacket.MatchString(entry) || chatRoomPacket.MatchString(strings.Replace(entry, "type", "action", 1)) || chatRoomPacket.MatchString(entry+" ") {
			t.Fatal("socket boundary")
		}
	}
}

func TestHistoryOnlyForLiveBoundOwner(t *testing.T) {
	for _, role := range []string{"admin", "user"} {
		active, forced, share := true, false, false
		g := &accessGate{origin: uiOrigin, sessions: map[string]accessSession{"a": {access: "synthetic", user: savedID + "@staff.invalid", role: role, localToken: "local", expiry: time.Now().Add(time.Minute)}}}
		g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			var body string
			switch r.URL.String() {
			case accountBase + "/me":
				body = fmt.Sprintf(`{"is_active":%t,"id":%q,"permissions":["ai:webui:use"],"roles":[%q]}`, active, savedID, role)
			case webuiLocal + "/api/v1/auths/":
				body = fmt.Sprintf(`{"email":%q,"role":"user","id":"local","permissions":{"chat":{"temporary_enforced":%t,"share":%t}}}`, savedID+"@staff.invalid", forced, share)
			default:
				t.Fatal("unexpected upstream")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(trustedRole) != "user" || r.Header.Get("Authorization") != "Bearer local" || r.Header.Get("Cookie") != "" {
				t.Fatal("wrong identity")
			}
			w.WriteHeader(204)
		})
		list := func(bind bool, status int) {
			r := httptest.NewRequest("GET", historyPath+"?page=1", nil)
			r.Host = "ai.alive.org.tw"
			r.AddCookie(&http.Cookie{Name: sid, Value: "a"})
			if bind {
				r.Header.Set("X-Document-Session", tabID(r))
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != status {
				t.Fatalf("%s %d instead of %d", role, w.Code, status)
			}
		}
		list(false, 403)
		list(true, 204)
		forced = true
		list(true, 403)
		forced, share = false, true
		list(true, 403)
		share, active = false, false
		list(true, 403)
		active = true
		list(true, 403)
	}
}
