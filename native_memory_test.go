package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNativeMemoryRequests(t *testing.T) {
	id := nativeMemoryPath + "/" + savedID
	for _, tc := range []struct {
		method, path, data string
		ok                 bool
	}{
		{"GET", nativeMemoryPath + "/?", "", true},
		{"GET", nativeMemoryPath + "/?folder_id=other", "", false},
		{"GET", nativeMemoryPath + "/?user_id=other", "", false},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","type":"user","path":"","folder_id":null}`, true},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","folder_id":"other"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","user_id":"other"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":"a","content":"b"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":null}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":" "}`, false},
		{"POST", nativeMemoryPath + "/add", `{"path":"x"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","path":"../x"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","type":"admin"}`, false},
		{"POST", nativeMemoryPath + "/add", `{"content":"偏好","path":"寫作/文體"}`, true},
		{"POST", nativeMemoryPath + "/search", `{"query":"偏好"}`, false},
		{"POST", nativeMemoryPath + "/update", `{"operations":[]}`, false},
		{"POST", id + "/update", `{"content":"改變","path":"","type":"context"}`, true},
		{"POST", id + "/update", `{"content":"改變","folder_id":null}`, false},
		{"POST", id + "/update", `{"id":"other","content":"改變"}`, false},
		{"DELETE", id, "", true},
		{"DELETE", id + "?folder_id=other", "", false},
		{"DELETE", nativeMemoryPath + "/delete/user", "", true},
		{"DELETE", nativeMemoryPath + "/delete/other", "", false},
		{"POST", nativeMemoryPath + "/reindex", "", false},
		{"POST", settingsPath + "/update", `{"ui":{"memory":true}}`, false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.data))
		r.Header.Set("Content-Type", "application/json")
		got := nativeMemoryRequest(r)
		if got != tc.ok {
			t.Errorf("%s %s %s: expected %v", tc.method, tc.path, tc.data, tc.ok)
		}
		if got && r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "folder_id") || int64(len(raw)) != r.ContentLength {
				t.Fatal("unexpected passthrough")
			}
		}
	}
	if !isNativeMemoryPath(httptest.NewRequest("POST", settingsPath+"/update", nil)) ||
		isNativeMemoryPath(httptest.NewRequest("GET", settingsPath+"/update", nil)) {
		t.Fatal("settings scoping")
	}
}

type nativeMemoryFixture struct {
	t                     *testing.T
	g                     *accessGate
	users                 map[string]accessSession
	set                   map[string]map[string]json.RawMessage
	records               map[string][]nativeMemoryRecord
	adds, updates, writes int
	failAdd               bool
}

func newNativeMemoryFixture(t *testing.T) *nativeMemoryFixture {
	f := &nativeMemoryFixture{
		t:       t,
		users:   map[string]accessSession{},
		set:     map[string]map[string]json.RawMessage{},
		records: map[string][]nativeMemoryRecord{},
	}
	f.g = &accessGate{desk: &desk{master: make([]byte, 32)}, origin: uiOrigin, sessions: map[string]accessSession{}}
	for _, name := range []string{"alice", "bob"} {
		v := accessSession{role: "user", user: name + "@staff.invalid", localToken: name + "-local", access: name + "-account", expiry: time.Now().Add(time.Hour)}
		f.users[name] = v
		f.g.sessions[name] = v
		f.set[v.user] = map[string]json.RawMessage{"otherSetting": json.RawMessage(`"preserve"`)}
	}
	f.g.client = &http.Client{Transport: localIAM(f.respond)}
	return f
}

func (f *nativeMemoryFixture) seed(name string, p personalMemory) {
	v := f.users[name]
	raw, _ := json.Marshal(p)
	encrypted := f.g.desk.aead("memory:v1:"+v.user).Seal(nil, nil, raw, []byte(memoryKey))
	f.set[v.user][memoryKey], _ = json.Marshal(encrypted)
}

func (f *nativeMemoryFixture) respond(r *http.Request) (*http.Response, error) {
	f.t.Helper()
	owner := r.Header.Get(trustedUser)
	name, _, _ := strings.Cut(owner, "@")
	v := f.users[name]
	if owner != v.user || r.Header.Get(trustedRole) != "user" || r.Header.Get("Authorization") != "Bearer "+v.localToken || r.Header.Get("Cookie") != "" {
		f.t.Fatal("native identity")
	}
	reply := func(status int, body any) (*http.Response, error) {
		raw, _ := json.Marshal(body)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}
	switch r.Method + " " + r.URL.String() {
	case "GET " + webuiLocal + settingsPath + "?raw=true":
		if f.set[owner] == nil {
			return reply(200, nil)
		}
		return reply(200, map[string]any{"ui": f.set[owner]})
	case "GET " + webuiLocal + "/api/v1/auths/":
		return reply(200, map[string]string{"email": owner, "role": "user", "id": "native-" + name})
	case "POST " + webuiLocal + settingsPath + "/update":
		f.writes++
		var patch nativeMemorySettingsDocument
		if json.NewDecoder(r.Body).Decode(&patch) != nil || len(patch.UI) == 0 {
			f.t.Fatal("bad settings")
		}
		for k, value := range patch.UI {
			if k != "memory" && k != memoryKey && k != "largeTextAsFile" && k != "webSearch" || strings.Contains(string(value), "偏好") {
				f.t.Fatal("unexpected native settings patch")
			}
			f.set[owner][k] = value
		}
		return reply(200, map[string]any{"ui": f.set[owner]})
	case "GET " + webuiLocal + nativeMemoryPath + "/":
		return reply(200, f.records[owner])
	case "POST " + webuiLocal + nativeMemoryPath + "/add":
		f.adds++
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["path"] != legacyMemoryPath || body["type"] != "user" {
			f.t.Fatal("bad migration")
		}
		path := body["path"]
		row := nativeMemoryRecord{ID: savedID, UserID: "native-" + name, Type: "user", Path: &path, Content: body["content"]}
		f.records[owner] = append(f.records[owner], row)
		if f.failAdd {
			f.failAdd = false
			return reply(503, nil)
		}
		return reply(200, row)
	case "POST " + webuiLocal + nativeMemoryPath + "/" + savedID + "/update":
		f.updates++
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil ||
			len(f.records[owner]) != 1 || body["content"] != f.records[owner][0].Content ||
			body["path"] != legacyMemoryPath || body["type"] != "user" {
			f.t.Fatal("bad retry")
		}
		return reply(200, f.records[owner][0])
	default:
		f.t.Fatal("unexpected native route", r.Method, r.URL.Path)
		return nil, fmt.Errorf("unexpected route")
	}
}

func (f *nativeMemoryFixture) setting(name, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest("POST", settingsPath+"/update", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(chatCookie(name))
	w := httptest.NewRecorder()
	f.g.nativeMemorySettingsUpdate(w, r, f.users[name])
	return w
}

func (f *nativeMemoryFixture) enabled(name string) bool {
	return f.g.nativeMemoryEnabled(context.Background(), f.users[name])
}

func (f *nativeMemoryFixture) legacy(name string) personalMemory {
	f.t.Helper()
	p, ok := f.g.memorySettings(context.Background(), f.users[name], nil)
	if !ok {
		f.t.Fatal("legacy preferences unavailable")
	}
	return p
}

func TestNativePersonalFileAndSearchPreferences(t *testing.T) {
	f := newNativeMemoryFixture(t)
	alice, bob := f.users["alice"], f.users["bob"]
	f.set[alice.user]["memory"] = json.RawMessage("false")
	for _, body := range []string{
		`{"ui":{"largeTextAsFile":null}}`, `{"ui":{"largeTextAsFile":"true"}}`,
		`{"ui":{"webSearch":"arbitrary"}}`, `{"ui":{"webSearch":true}}`,
	} {
		if w := f.setting("alice", body); w.Code != 400 {
			t.Fatalf("accepted invalid preference: %d", w.Code)
		}
	}
	if w := f.setting("alice", `{"ui":{"largeTextAsFile":true,"webSearch":"always","system":"ignore"},"user_id":"bob"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if f.enabled("alice") || !f.enabled("bob") || f.adds != 0 || string(f.set[alice.user]["largeTextAsFile"]) != "true" || string(f.set[alice.user]["webSearch"]) != `"always"` || f.set[bob.user]["largeTextAsFile"] != nil {
		t.Fatal("preference change affected memory or another owner")
	}
	if w := f.setting("alice", `{"ui":{"largeTextAsFile":false,"webSearch":null}}`); w.Code != 200 || string(f.set[alice.user]["largeTextAsFile"]) != "false" || string(f.set[alice.user]["webSearch"]) != "null" {
		t.Fatal("preference restoration failed", w.Code)
	}
}

func TestNativeMemoryDefaultOn(t *testing.T) {
	f := newNativeMemoryFixture(t)
	alice := f.users["alice"]
	delete(f.set, alice.user)
	if !f.enabled("alice") || !f.enabled("bob") || f.writes != 0 {
		t.Fatal("default must be on for new and existing users")
	}
	f.set[alice.user] = map[string]json.RawMessage{}
	for _, invalid := range []string{`null`, `"true"`, `1`} {
		f.set[alice.user]["memory"] = json.RawMessage(invalid)
		if f.enabled("alice") {
			t.Fatal("invalid settings enabled memory")
		}
	}
	if w := f.setting("alice", `{"ui":{"memory":false}}`); w.Code != 200 || f.enabled("alice") || !f.enabled("bob") {
		t.Fatal("explicit opt-out lost or changed another user")
	}
	bob := f.users["bob"]
	old := personalMemory{Version: "original", Enabled: true, Text: "my preference"}
	f.seed("bob", old)
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(chatCookie("bob"))
	before := f.writes
	ticket := strings.TrimSpace(f.g.personalize(r, bob, savedID, "請用日文回答", false))
	if !strings.HasPrefix(ticket, ticketPrefix) || f.writes != before || f.legacy("bob") != old {
		t.Fatal("legacy preferences must be read-only before migration")
	}
	if w := f.setting("bob", `{"ui":{"memory":false}}`); w.Code != 200 || f.enabled("bob") {
		t.Fatal("opt-out failed")
	}
	if _, ok := f.g.memory.tickets.Load(ticket); ok {
		t.Fatal("outstanding legacy preference survived opt-out")
	}
}

func TestNativeMemoryMigration(t *testing.T) {
	f := newNativeMemoryFixture(t)
	old := personalMemory{Version: "original", Text: "其他偏好", Enabled: true, Habits: habits{
		Language: habit{Value: "英文", Pending: "日文"}, Length: habit{Value: "精簡"}, Format: habit{Value: "表格"},
	}}
	f.seed("alice", old)
	f.set[f.users["alice"].user]["memory"] = json.RawMessage("false")
	if f.enabled("alice") || !f.enabled("bob") {
		t.Fatal("explicit opt-out or default lost")
	}
	for _, body := range []string{
		`{"ui":{"memory":"true"}}`, `{"ui":{"memory":null}}`, `{"ui":{"memory":true,"memory":false}}`,
		`{"ui":{"system":"arbitrary"}}`,
	} {
		if w := f.setting("alice", body); w.Code != 400 {
			t.Fatal("invalid setting", w.Code)
		}
	}
	if f.writes != 0 || f.adds != 0 {
		t.Fatal("unexpected write")
	}
	// A failed embed can leave a committed native row. Preserve and continue
	// the source until a retry has verified that exact user's native record.
	f.failAdd = true
	enable := `{"ui":{"memory":true,"system":"ignored","hhcMemoryV1":"ignored"},"user_id":"bob"}`
	if w := f.setting("alice", enable); w.Code != 503 || f.enabled("alice") || f.legacy("alice") != old || f.adds != 1 || f.writes != 0 {
		t.Fatal("failed native migration")
	}
	if w := f.setting("alice", enable); w.Code != 200 || f.adds != 1 || f.updates != 1 || !f.enabled("alice") {
		t.Fatal("resumed native migration", w.Code, w.Body.String())
	}
	alice := f.users["alice"]
	row := f.records[alice.user][0]
	if row.Content != "常用語言：英文\n偏好篇幅：精簡\n偏好格式：表格\n其他偏好：其他偏好" ||
		!f.enabled("bob") || len(f.records[f.users["bob"].user]) != 0 || string(f.set[alice.user]["otherSetting"]) != `"preserve"` {
		t.Fatal("migration content and isolation")
	}
	after := f.legacy("alice")
	if after.Enabled || !after.Migrated || after.Text != old.Text || after.Habits != old.Habits {
		t.Fatal("source was lost or remains active")
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(chatCookie("alice"))
	if g := f.g.personalize(r, alice, savedID, "請用日文回答", false); g != "" {
		t.Fatal("legacy injection after migration")
	}
	// Native memory remains independent. Disabling, removing a native row,
	// and opting in again do not resurrect the former source.
	delete(f.records, alice.user)
	if w := f.setting("alice", `{"ui":{"memory":false}}`); w.Code != 200 || f.enabled("alice") {
		t.Fatal("disable", w.Code)
	}
	if w := f.setting("alice", enable); w.Code != 200 || !f.enabled("alice") || f.adds != 1 || f.updates != 1 {
		t.Fatal("duplicate or resurrected import", w.Code)
	}
	// A stale session never gets to update the other user's settings.
	delete(f.g.sessions, "bob")
	before := f.writes
	if w := f.setting("bob", enable); w.Code != 403 || f.writes != before {
		t.Fatal("stale session")
	}
}

func TestNativeMemoryDisabledLegacyDoesNotImport(t *testing.T) {
	f := newNativeMemoryFixture(t)
	f.seed("alice", personalMemory{Version: "original", Enabled: false, Text: "paused preference"})
	if w := f.setting("alice", `{"ui":{"memory":true}}`); w.Code != 200 ||
		f.adds != 0 || !f.enabled("alice") || !f.legacy("alice").Migrated ||
		f.legacy("alice").Text != "paused preference" {
		t.Fatal("disabled preference imported or lost")
	}
}

func TestNativeMemoryMigrationConflict(t *testing.T) {
	f := newNativeMemoryFixture(t)
	old := personalMemory{Version: "original", Enabled: true, Text: "my preference"}
	f.seed("alice", old)
	f.set[f.users["alice"].user]["memory"] = json.RawMessage("false")
	path := legacyMemoryPath
	f.records[f.users["alice"].user] = []nativeMemoryRecord{{ID: savedID, UserID: "native-alice", Type: "user", Path: &path, Content: "different native content"}}
	if w := f.setting("alice", `{"ui":{"memory":true}}`); w.Code != 503 ||
		f.adds != 0 || f.updates != 0 || f.writes != 0 || f.legacy("alice") != old || f.enabled("alice") {
		t.Fatal("migration overwrote a conflict or changed the source")
	}
}

func TestNativeMemoryConcurrentOptIn(t *testing.T) {
	f := newNativeMemoryFixture(t)
	f.seed("alice", personalMemory{Version: "legacy", Text: "persistent", Enabled: true})
	responses := make(chan int, 2)
	for range 2 {
		go func() {
			responses <- f.setting("alice", `{"ui":{"memory":true}}`).Code
		}()
	}
	if <-responses != 200 || <-responses != 200 || f.adds != 1 || f.updates != 0 ||
		!f.enabled("alice") || !f.legacy("alice").Migrated {
		t.Fatal("concurrent opt-in duplicated the native row")
	}
}
