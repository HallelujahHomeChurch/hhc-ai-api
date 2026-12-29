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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	childAccount      = "11111111-1111-4111-8111-111111111111"
	otherChildAccount = "22222222-2222-4222-8222-222222222222"
	parentChat        = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	parentTurn        = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	childChat         = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	childTurn         = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

type nativeChildFixture struct {
	g                              *accessGate
	key, token                     string
	child                          nativeChildIdentity
	revoked, localRevoked, demoted bool
}

func newNativeChildFixture(t *testing.T) *nativeChildFixture {
	t.Helper()
	f := &nativeChildFixture{token: strings.Repeat("s", 72)}
	g := &accessGate{subagents: true, origin: uiOrigin, sessions: map[string]accessSession{},
		desk: &desk{slots: make(chan struct{}, 2)}, worker: &workerQueue{}}
	f.g = g
	for _, id := range []string{childAccount, otherChildAccount} {
		g.sessions[id] = accessSession{user: id + "@staff.invalid", role: "admin", access: "account-" + id,
			localToken: "webui-" + id, expiry: time.Now().Add(5 * time.Minute)}
	}
	g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		reply := func(body any) (*http.Response, error) {
			b, _ := json.Marshal(body)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		}
		switch r.URL.String() {
		case accountBase + "/me":
			id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer account-")
			role := "admin"
			if id == childAccount && f.demoted {
				role = "user"
			}
			return reply(map[string]any{"id": id, "is_active": !(id == childAccount && f.revoked), "roles": []string{role}, "permissions": []string{"ai:webui:use"}})
		case webuiLocal + "/api/v1/auths/":
			id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer webui-")
			return reply(map[string]any{"id": "local-" + id, "email": id + "@staff.invalid", "role": "user",
				"permissions": map[string]any{"chat": map[string]bool{"temporary_enforced": false, "share": false}}})
		case webuiLocal + nativeChildInspect:
			if r.Header.Get("Authorization") != "Bearer "+f.token || f.localRevoked {
				return nil, ErrUnavailable
			}
			return reply(f.child)
		case webuiLocal + historyPath + parentChat:
			id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer webui-")
			return reply(map[string]any{"id": parentChat, "user_id": "local-" + id})
		case webuiLocal + historyPath + childChat:
			return reply(map[string]any{"id": childChat, "user_id": "local-" + childAccount,
				"meta": map[string]any{"internal": true, "type": "subagent", "mode": "foreground", "parent_chat_id": parentChat}})
		default:
			t.Errorf("unexpected local route %s", r.URL.Path)
			return nil, ErrUnavailable
		}
	})}
	r := httptest.NewRequest(http.MethodPost, "/api/chat/completions", nil)
	r.AddCookie(&http.Cookie{Name: sid, Value: childAccount})
	g.issueNativeRun(r, g.sessions[childAccount], "local-"+childAccount, parentChat, parentTurn)
	f.key = r.Header.Get(nativeRunHeader)
	if f.key == "" {
		t.Fatal("grant not issued")
	}
	f.child = nativeChildIdentity{UserID: "local-" + childAccount, Email: childAccount + "@staff.invalid", Role: "user", Type: "subagent",
		Binding: nativeRunBinding(f.key), Parent: parentChat, ParentTurn: parentTurn, Child: childChat, ChildTurn: childTurn, Delegation: "deleg_abcd0123"}
	return f
}

func (f *nativeChildFixture) request(path string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	r.Host = "127.0.0.1:8082"
	r.Header.Set(nativeRunHeader, f.key)
	r.Header.Set(nativeChildHeader, f.token)
	r.Header.Set("Authorization", "Bearer "+f.token)
	return r
}

func TestNativeChildBinding(t *testing.T) {
	cases := []struct {
		name  string
		alter func(*nativeChildFixture, *http.Request)
	}{
		{"foreign identity", func(f *nativeChildFixture, r *http.Request) { f.child.UserID = "local-" + otherChildAccount }},
		{"foreign Account email", func(f *nativeChildFixture, r *http.Request) { f.child.Email = otherChildAccount + "@staff.invalid" }},
		{"wrong role", func(f *nativeChildFixture, r *http.Request) { f.child.Role = "admin" }},
		{"wrong parent turn", func(f *nativeChildFixture, r *http.Request) { f.child.ParentTurn = childTurn }},
		{"wrong parent chat", func(f *nativeChildFixture, r *http.Request) { f.child.Parent = childChat }},
		{"automation", func(f *nativeChildFixture, r *http.Request) { f.child.Type = "automation" }},
		{"invalid binding", func(f *nativeChildFixture, r *http.Request) { f.child.Binding = strings.Repeat("0", 64) }},
		{"revoked Account", func(f *nativeChildFixture, r *http.Request) { f.revoked = true }},
		{"admin demotion", func(f *nativeChildFixture, r *http.Request) { f.demoted = true }},
		{"revoked WebUI JWT", func(f *nativeChildFixture, r *http.Request) { f.localRevoked = true }},
		{"logout with another live session", func(f *nativeChildFixture, r *http.Request) { delete(f.g.sessions, childAccount) }},
		{"expired grant", func(f *nativeChildFixture, r *http.Request) {
			f.g.nativeRuns[nativeRunBinding(f.key)].expiry = time.Now().Add(-time.Second)
		}},
		{"missing token", func(f *nativeChildFixture, r *http.Request) { r.Header.Del(nativeChildHeader) }},
		{"duplicate capability", func(f *nativeChildFixture, r *http.Request) { r.Header.Add(nativeRunHeader, f.key) }},
		{"foreign bearer", func(f *nativeChildFixture, r *http.Request) { r.Header.Set("Authorization", "Bearer foreign") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeChildFixture(t)
			r := f.request("/mcp")
			tc.alter(f, r)
			if _, ok := f.g.nativeMCPPrincipal(r); ok {
				t.Fatal("invalid child admitted")
			}
		})
	}
	f := newNativeChildFixture(t)
	p, ok := f.g.nativeMCPPrincipal(f.request("/mcp"))
	if !ok || !p.childReadOnly() || p.session.user != childAccount+"@staff.invalid" || p.session.role != "admin" {
		t.Fatal("owner rejected")
	}
	f.revoked = true
	if p.active(t.Context()) {
		t.Fatal("active tool survived Account revoke")
	}
}

func TestNativeChildBridgeActor(t *testing.T) {
	f := newNativeChildFixture(t)
	serviceToken := opaque()
	want := httptest.NewRequest("POST", "/", nil)
	attachActor(want, childAccount+"@staff.invalid", serviceToken)
	calls := 0
	bridge := f.g.chatBridge("https://hhc-ai-api.internal.test.region.azurecontainerapps.io", serviceToken, localIAM(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("X-HHC-AI-Actor") != want.Header.Get("X-HHC-AI-Actor") ||
			r.Header.Get("Authorization") != "Bearer "+serviceToken ||
			r.Header.Get(nativeRunHeader) != "" || r.Header.Get(nativeChildHeader) != "" || r.Header.Get("X-OpenWebUI-User-Email") != "" {
			t.Fatal("actor or credential boundary")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	for _, path := range []string{"/chat/completions", "/embeddings"} {
		r := f.request(path)
		r.Header.Set("X-OpenWebUI-User-Email", otherChildAccount+"@staff.invalid")
		w := httptest.NewRecorder()
		bridge.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("child inference status %d", w.Code)
		}
	}
	f.revoked = true
	w := httptest.NewRecorder()
	bridge.ServeHTTP(w, f.request("/chat/completions"))
	if w.Code == 200 || calls != 2 {
		t.Fatal("revoked child consumed quota")
	}
}

func nativeChildMCPClient(t *testing.T, f *nativeChildFixture) *mcp.ClientSession {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Host = "127.0.0.1:8082"; f.g.nativeMCP(w, r) }))
	t.Cleanup(host.Close)
	httpClient := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		r.Header.Set(nativeRunHeader, f.key)
		r.Header.Set(nativeChildHeader, f.token)
		r.Header.Set("Authorization", "Bearer "+f.token)
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: host.URL + "/mcp", HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestNativeChildMCPReadOnly(t *testing.T) {
	f := newNativeChildFixture(t)
	c := nativeChildMCPClient(t, f)
	list, err := c.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 4 {
		t.Fatalf("child tools %v", err)
	}
	for _, tool := range list.Tools {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Name == "hhc_backend_execute" || tool.Name == "windows_split_submit" {
			t.Fatalf("child mutation surfaced: %s", tool.Name)
		}
	}
	for _, name := range []string{"hhc_backend_execute", "windows_split_submit"} {
		if result, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}); err == nil && !result.IsError {
			t.Fatal("mutation executed")
		}
	}
	parent := nativeTestSession(t, f.g, f.g.sessions[childAccount].localToken)
	parentList, err := parent.ListTools(t.Context(), nil)
	if err != nil || len(parentList.Tools) != 6 {
		t.Fatal("parent lost original admin tools")
	}
	p, _ := f.g.nativeMCPPrincipal(f.request("/mcp"))
	if result, _ := f.g.nativeConfirmation(p, "backend", "fixture", agentProposal{}); result == nil || !result.IsError {
		t.Fatal("issued parent confirmation from child")
	}
	f.revoked = true
	if _, err = c.ListTools(t.Context(), nil); err == nil {
		t.Fatal("revoked child tool discovery")
	}
}

func TestNativeChildPersonalReadIsolation(t *testing.T) {
	store := fixtureStore(t)
	f := newNativeChildFixture(t)
	f.g.mcp = &mcpRegistry{links: store, read: func(string) ([]byte, error) { return []byte("[]"), nil }}
	for _, id := range []string{childAccount, otherChildAccount} {
		key := store.personalKey(id + "@staff.invalid")
		st, err := store.personalLoad(t.Context(), store.db, key, false)
		if err != nil {
			t.Fatal(err)
		}
		st.Servers = append(st.Servers, personalServer{ID: id, Name: id, URL: "https://example.invalid/mcp", Auth: "bearer", Secret: "fixture-secret",
			Tools: []personalTool{
				{Name: "find", Description: "fixture", ReadOnly: true, Schema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"],"additionalProperties":false}`)},
				{Name: "write", Description: "fixture", Schema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"],"additionalProperties":false}`)},
			}})
		if !store.personalSave(t.Context(), key, st) {
			t.Fatal("save personal fixture")
		}
	}
	c := nativeChildMCPClient(t, f)
	list, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	personal := 0
	for _, tool := range list.Tools {
		if strings.HasPrefix(tool.Name, "personal_") {
			personal++
			if !strings.Contains(tool.Title, childAccount) || strings.Contains(tool.Title, otherChildAccount) || !tool.Annotations.ReadOnlyHint {
				t.Fatal("wrong personal grant")
			}
		}
	}
	if personal != 1 {
		t.Fatal("child personal read tools", personal)
	}
}

func TestNativeChildTabAndCancel(t *testing.T) {
	f := newNativeChildFixture(t)
	owns := func(id string) bool { return id == parentChat || id == childChat }
	access := func(parent, child string) bool {
		return f.g.nativeChildView(httptest.NewRequest("GET", "/", nil), f.g.sessions[childAccount], "local-"+childAccount, parent, child)
	}
	if !historyRequest(httptest.NewRequest("GET", historyPath+parentChat+"/children", nil), owns, access) ||
		historyRequest(httptest.NewRequest("GET", historyPath+parentChat+"/children", nil), owns) {
		t.Fatal("children route boundary")
	}
	view := func(href string) bool {
		body := fmt.Sprintf(`{"state":{"schemaVersion":1,"selectedMachineId":null,"panels":{"tabs":[{"id":"main-chat","kind":"chat"},{"id":"chat:%s","kind":"chat","label":"child","href":"%s","chatId":"%s","initialDraft":""},{"id":"ffffffff-ffff-4fff-8fff-ffffffffffff","kind":"files","label":"Files"}],"activeId":"main-chat","activeGroupId":"default","history":[],"groups":[],"layout":{}}}}`, childTurn, href, childChat)
		r := httptest.NewRequest("POST", historyPath+parentChat+"/view", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		return historyRequest(r, owns, access)
	}
	if !view("/c/"+childChat) || view("/workspace") {
		t.Fatal("child view boundary")
	}
	r := httptest.NewRequest("POST", historyPath+parentChat+"/runs/cancel", nil)
	r.AddCookie(&http.Cookie{Name: sid, Value: childAccount})
	f.g.cancelNativeRuns(r, parentChat)
	if _, ok := f.g.nativeChildPrincipal(f.request("/chat/completions")); ok {
		t.Fatal("cancelled grant survived")
	}
}

func TestNativeChildPublicHeaderStripped(t *testing.T) {
	f := newNativeChildFixture(t)
	r := httptest.NewRequest("GET", nativeChildInspect, nil)
	r.Header.Set(nativeRunHeader, f.key)
	r.Header.Set(nativeChildHeader, f.token)
	w := httptest.NewRecorder()
	f.g.ServeHTTP(w, r)
	if w.Code == 200 || nativeChildHeaders(r) {
		t.Fatal("public introspection accepted")
	}
}

func TestNativeChildNewParentAndCapacity(t *testing.T) {
	f := newNativeChildFixture(t)
	grant := f.g.nativeRuns[nativeRunBinding(f.key)]
	grant.parent = "" // first saved turn: WebUI creates the real chat ID
	if _, ok := f.g.nativeChildPrincipal(f.request("/chat/completions")); !ok || grant.parent != parentChat {
		t.Fatal("first saved parent could not bind")
	}
	f.child.Child = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	f.child.Delegation = "deleg_01234567"
	if _, ok := f.g.nativeChildPrincipal(f.request("/chat/completions")); !ok {
		t.Fatal("second child denied")
	}
	f.child.Child = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	f.child.Delegation = "deleg_76543210"
	if _, ok := f.g.nativeChildPrincipal(f.request("/chat/completions")); ok {
		t.Fatal("child capacity exceeded")
	}
}

func TestNativeChildOrdinaryStaff(t *testing.T) {
	f := newNativeChildFixture(t)
	f.demoted = true
	user := f.g.sessions[childAccount]
	user.role = "user"
	delete(f.g.sessions, childAccount)
	const browser = "fresh-user-browser"
	f.g.sessions[browser] = user
	r := httptest.NewRequest(http.MethodPost, "/api/chat/completions", nil)
	r.AddCookie(&http.Cookie{Name: sid, Value: browser})
	f.g.issueNativeRun(r, user, f.child.UserID, parentChat, parentTurn)
	f.key = r.Header.Get(nativeRunHeader)
	f.child.Binding = nativeRunBinding(f.key)
	p, ok := f.g.nativeChildPrincipal(f.request("/chat/completions"))
	if !ok || p.session.role != "user" || p.session.user != user.user {
		t.Fatal("eligible regular member denied")
	}
	c := nativeChildMCPClient(t, f)
	list, err := c.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 0 {
		t.Fatal("ordinary member received administrator tools")
	}
}
