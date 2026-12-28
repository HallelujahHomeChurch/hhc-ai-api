package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

func TestNativeMCPAuthAndTools(t *testing.T) {
	s := fixtureStore(t)
	const alice = "22222222-2222-4222-8222-222222222222"
	const bob = "33333333-3333-4333-8333-333333333333"
	b := mcpBinding{ID: "drive", Label: "GoogleDrive", Role: "user", Skill: "hhc-shared-test12345678901234567890", Tool: "search_files",
		OAuth: &personalOAuth{Provider: "drive", ClientID: "fixture-app.apps.googleusercontent.com", ClientSecret: strings.Repeat("s", 35)}}
	admin := b
	admin.ID, admin.Label, admin.Role = "admin", "AdminDrive", "admin"
	var revoked atomic.Bool
	reply := func(body string) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	g := &accessGate{origin: uiOrigin, desk: &desk{slots: make(chan struct{}, 2)}, sessions: map[string]accessSession{}}
	sess := func(id, role string) accessSession {
		return accessSession{access: "account-" + id, user: id + "@staff.invalid", role: role, localToken: "native-" + id, expiry: time.Now().Add(time.Hour), links: &personalLinks{}}
	}
	av, bv := sess(alice, "user"), sess(bob, "admin")
	g.sessions["alice"], g.sessions["bob"] = av, bv
	g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case accountBase + "/me":
			switch r.Header.Get("Authorization") {
			case "Bearer " + av.access:
				return reply(fmt.Sprintf(`{"id":%q,"is_active":%t,"permissions":["ai:webui:use"]}`, alice, !revoked.Load()))
			case "Bearer " + bv.access:
				return reply(fmt.Sprintf(`{"id":%q,"is_active":true,"roles":["admin"]}`, bob))
			}
		case webuiLocal + "/api/v1/auths/":
			return reply(fmt.Sprintf(`{"email":%q,"role":"user","id":"native-fixture"}`, r.Header.Get(trustedUser)))
		case webuiLocal + skillsPath + "/id/" + b.Skill:
			return reply(fmt.Sprintf(`{"id":%q,"name":"共用 · 測試","content":"fixture","version_id":"1","is_active":true}`, b.Skill))
		}
		t.Error("unexpected account or model call")
		return nil, ErrUnavailable
	})}
	var refresh, searches atomic.Int32
	g.mcp = &mcpRegistry{
		links: s,
		read: func(path string) ([]byte, error) {
			switch path {
			case mcpFile:
				return json.Marshal([]mcpBinding{b, admin})
			case mcpDir + "google-client-secret":
				return []byte(b.OAuth.ClientSecret), nil
			default:
				return nil, ErrUnavailable
			}
		},
		transport: localIAM(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Cookie") != "" || strings.Contains(fmt.Sprint(r.Header), "X-Hhc") || r.Header.Get("Authorization") == "Bearer "+av.localToken {
				t.Error("local or Account identity leaked")
			}
			if r.URL.String() == driveSearch.oauth.TokenURL {
				refresh.Add(1)
				if r.FormValue("refresh_token") != "offline-fixture" {
					t.Error("wrong refresh grant")
				}
				return reply(fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-fixture","refresh_token":"rotated-fixture","expires_in":3600,"scope":%q}`, driveSearch.scope))
			}
			searches.Add(1)
			if r.URL.Host != "www.googleapis.com" || r.Header.Get("Authorization") != "Bearer access-fixture" || !strings.Contains(r.URL.Query().Get("q"), "fixture") {
				t.Error("wrong drive scope or query")
			}
			return reply(`{"files":[{"name":"fixture found","id":"never forward","snippet":"never forward"}]}`)
		}),
	}
	activateFixture(t, g.mcp)
	snapshot := g.mcp.selection(t.Context())
	if snapshot == nil {
		t.Fatal("catalog")
	}
	key := s.owner(av.user, b, driveSearch)
	gen, err := s.reset(t.Context(), key, true)
	if err != nil || !s.link(t.Context(), key, gen, &oauth2.Token{AccessToken: "expired-fixture", RefreshToken: "offline-fixture", TokenType: "Bearer", Expiry: time.Now().Add(-time.Minute)}, snapshot.version) {
		t.Fatal("cloud grant fixture")
	}
	pkey := s.personalKey(av.user)
	st, err := s.personalLoad(t.Context(), s.db, pkey, false)
	if err != nil {
		t.Fatal("personal fixture")
	}
	st.Servers = append(st.Servers, personalServer{ID: "private", Name: "Private fixture", URL: "https://example.invalid/mcp", Auth: "bearer", Secret: "private-secret",
		Tools: []personalTool{{Name: "find", Description: "Synthetic search", Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`), ReadOnly: true}}})
	if !s.personalSave(t.Context(), pkey, st) {
		t.Fatal("personal tool fixture")
	}

	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:8082"
		g.nativeMCP(w, r)
	}))
	defer host.Close()
	connect := func(token string) (*mcp.ClientSession, error) {
		client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			r.Header.Set("Authorization", "Bearer "+token)
			return http.DefaultTransport.RoundTrip(r)
		})}
		return mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: host.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	}
	if c, err := connect("invalid"); err == nil {
		c.Close()
		t.Fatal("unauthorized native token")
	}
	c, err := connect(av.localToken)
	if err != nil {
		t.Fatal("MCP initialize")
	}
	defer c.Close()
	list, err := c.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 2 {
		t.Fatalf("tool list %v", err)
	}
	var cloudName, personalName string
	for _, tool := range list.Tools {
		wire, _ := json.Marshal(tool)
		if strings.Contains(string(wire), "private-secret") || strings.Contains(string(wire), "example.invalid") || strings.Contains(string(wire), "AdminDrive") || len(tool.Name) > 48 {
			t.Fatal("unexpected tool fields")
		}
		if strings.HasPrefix(tool.Name, "shared_") {
			cloudName = tool.Name
		} else {
			personalName = tool.Name
		}
	}
	if cloudName == "" || personalName == "" {
		t.Fatal("missing native tools")
	}
	if failed, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: personalName, Arguments: map[string]any{"unexpected": "fixture"}}); err == nil && !failed.IsError {
		t.Fatal("invalid private schema")
	}
	result, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: cloudName, Arguments: map[string]string{"query": "fixture"}})
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != "1. fixture found" || refresh.Load() != 1 || searches.Load() != 1 {
		t.Fatalf("cloud tool result %v", err)
	}
	c2, err := connect(bv.localToken)
	if err != nil {
		t.Fatal("another user's native session")
	}
	defer c2.Close()
	list2, err := c2.ListTools(t.Context(), nil)
	if err != nil || len(list2.Tools) != 4 || list2.Tools[0].Name != "hhc_backend_choices" || list2.Tools[1].Name != "hhc_backend_execute" || list2.Tools[2].Name != "hhc_backend_operations" || list2.Tools[3].Name != "hhc_backend_preview" {
		t.Fatal("cross-user tools exposed")
	}
	if failed, err := c2.CallTool(t.Context(), &mcp.CallToolParams{Name: cloudName, Arguments: map[string]string{"query": "fixture"}}); err == nil && !failed.IsError {
		t.Fatal("another user's grant used")
	}
	if _, err := s.reset(t.Context(), key, false); err != nil {
		t.Fatal("revoke grant")
	}
	if failed, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: cloudName, Arguments: map[string]string{"query": "fixture"}}); err == nil && !failed.IsError {
		t.Fatal("revoked cloud grant used")
	}
	revoked.Store(true)
	if _, err := c.ListTools(t.Context(), nil); err == nil || searches.Load() != 1 {
		t.Fatal("revoked identity used")
	}
}

func TestNativeMCPBoundary(t *testing.T) {
	g := &accessGate{}
	for _, carrier := range []string{"https://ai.alive.org.tw/mcp", "http://127.0.0.1:8082/mcp?bad=1", "http://127.0.0.1:8082/invalid"} {
		r := httptest.NewRequest(http.MethodPost, carrier, nil)
		w := httptest.NewRecorder()
		g.nativeMCP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatal("unexpected boundary")
		}
	}
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8082/mcp", nil)
	r.Header.Set("Origin", "https://example.invalid")
	r.Header.Set("Authorization", "Bearer unsupported")
	w := httptest.NewRecorder()
	g.nativeMCP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal("browser can connect loopback MCP")
	}
	if _, ok := g.nativeMCPPrincipal(r.WithContext(context.Background())); ok {
		t.Fatal("unknown token accepted")
	}
}

func TestNativeMCPNAS(t *testing.T) {
	f := serviceFixture(t, "user")
	delete(f.g.sessions, "another")
	const second = "33333333-3333-4333-8333-333333333333"
	other := f.g.sessions[nasTestCookie]
	other.user, other.access, other.localToken = second+"@staff.invalid", "second", "second-local"
	f.g.sessions["second"] = other
	iam := f.g.client.Transport
	f.g.client.Transport = localIAM(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case r.URL.String() == accountBase+"/me" && r.Header.Get("Authorization") == "Bearer second":
			body = `{"id":"` + second + `","is_active":true,"permissions":["ai:webui:use"]}`
		case r.URL.String() == webuiLocal+"/api/v1/auths/" && r.Header.Get("Authorization") == "Bearer second-local":
			body = `{"email":"` + other.user + `","role":"user"}`
		default:
			return iam.RoundTrip(r)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:8082"
		f.g.nativeMCP(w, r)
	}))
	defer host.Close()
	connect := func(token string) *mcp.ClientSession {
		client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
			r.Header.Set("Authorization", "Bearer "+token)
			return http.DefaultTransport.RoundTrip(r)
		})}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: host.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1,
		}, nil)
		if err != nil {
			t.Fatal("native NAS initialize")
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	a, b := connect("local"), connect("second-local")
	list, err := a.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 3 {
		t.Fatal("missing NAS tools")
	}
	for _, tool := range list.Tools {
		if tool.Name == "nas_search" && (!strings.Contains(tool.Description, "reader-only") || !strings.Contains(tool.Description, `"週報":["/docs"]`)) {
			t.Fatal("NAS policy or search hints missing")
		}
	}
	call := func(c *mcp.ClientSession, name string, args map[string]string, want bool) string {
		t.Helper()
		result, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		success := err == nil && result != nil && !result.IsError
		if success != want {
			t.Fatalf("%s success=%t expected=%t, err=%v", name, success, want, err)
		}
		if !success {
			return ""
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	call(a, "nas_search", map[string]string{"root": "/unauthorized", "query": "Item"}, false)
	f.provider.check("")
	raw := call(a, "nas_search", map[string]string{"root": "/docs", "query": "Item"}, true)
	var selection struct {
		Search string      `json:"search_id"`
		Files  []nasChoice `json:"files"`
	}
	if json.Unmarshal([]byte(raw), &selection) != nil || !nasTab.MatchString(selection.Search) || len(selection.Files) != 1 ||
		selection.Files[0].Name != "sub/Item.PDF" || strings.Contains(raw, "test&+") || strings.Contains(raw, "/docs/") {
		t.Fatal("native selection exposed protected metadata")
	}
	args := map[string]string{"search_id": selection.Search, "handle": selection.Files[0].Handle}
	call(b, "nas_read", args, false)
	f.provider.check("login,start,list,clean,getinfo")
	if text := call(a, "nas_read", args, true); text != "entire\npreview" {
		t.Fatal("native read missing preview text")
	}
	call(a, "nas_read", args, false)
	if f.converted.Load() != 1 {
		t.Fatal("one-use handle failed")
	}
	call(a, "nas_close_search", map[string]string{"search_id": selection.Search}, true)
	f.loggedOut()
	f.provider.check("login,start,list,clean,getinfo,getinfo,download,getinfo,logout")
}

func nativeTestSession(t *testing.T, g *accessGate, token string, opts ...*mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:8082"
		g.nativeMCP(w, r)
	}))
	t.Cleanup(host.Close)
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer "+token)
		return http.DefaultTransport.RoundTrip(r)
	})}
	var options *mcp.ClientOptions
	if len(opts) != 0 {
		options = opts[0]
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, options).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: host.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal("native MCP initialize")
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func nativeTestCall(t *testing.T, c *mcp.ClientSession, name string, args any, want bool) string {
	t.Helper()
	result, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	success := err == nil && result != nil && !result.IsError && len(result.Content) == 1
	if success != want {
		t.Fatalf("%s success=%t expected=%t err=%v", name, success, want, err)
	}
	if !success {
		return ""
	}
	return result.Content[0].(*mcp.TextContent).Text
}

func TestNativeMCPBackend(t *testing.T) {
	a := agentSetup(t)
	a.g.desk = &desk{slots: make(chan struct{}, 2)}
	a.handle = func(r *http.Request) string {
		if r.Method != "GET" {
			a.writes.Add(1)
			t.Error("native broker invoked write or created provider confirmation")
			return `{}`
		}
		switch r.URL.Path {
		case "/api/operations/me/access":
			return `{"version":1}`
		case "/api/admin/legal/common":
			return `{"data":{"version":8,"termsVersion":"t1","privacyNoticeVersion":"p2"}}`
		case "/api/line/harness/admin/groups":
			return `{"groups":[{"id":"fixture-group","display_name":"測試群組","state":"active","bookingOnly":false,"revision":"2"}]}`
		default:
			t.Error("unexpected admin query")
			return `{}`
		}
	}
	c := nativeTestSession(t, a.g, "local")
	read := func(name string, args any, want bool) string { return nativeTestCall(t, c, name, args, want) }
	ops := read("hhc_backend_operations", map[string]string{}, true)
	if !strings.Contains(ops, "news.create") || !strings.Contains(ops, "bookings.approve") || !strings.Contains(ops, "legal.inspect") {
		t.Fatal("missing approved backend operations")
	}
	preview := func(op string, v map[string]string) map[string]any {
		return map[string]any{"operation": op, "values": v}
	}
	if raw := read("hhc_backend_preview", preview("legal.inspect", map[string]string{"scope": "common"}), true); !strings.Contains(raw, `"requires_confirmation":false`) || !strings.Contains(raw, "草稿版本 8") {
		t.Fatal("missing legal read content")
	}
	if raw := read("hhc_backend_preview", preview("news.create", map[string]string{"title": "測試", "body": "內容", "date": "2026-12-27"}), true); !strings.Contains(raw, `"requires_confirmation":true`) || !strings.Contains(raw, "https://admin.alive.org.tw/") || strings.Contains(raw, "ticket") {
		t.Fatal("unexpected write preview contract")
	}
	if raw := read("hhc_backend_choices", map[string]string{"operation": "groups.disable"}, true); !strings.Contains(raw, "fixture-group") {
		t.Fatal("missing LINE choices")
	}
	read("hhc_backend_preview", preview("groups.disable", map[string]string{"id": "not-found"}), false)
	read("hhc_backend_preview", preview("groups.disable", map[string]string{"id": "fixture-group"}), true)
	read("hhc_backend_preview", map[string]any{"operation": "news.create", "values": map[string]string{}, "ticket": "forged"}, false)
	read("hhc_backend_preview", preview("/priv/v1/catalog", map[string]string{}), false)
	if a.writes.Load() != 0 || len(a.g.proposals.bySession) != 0 {
		t.Fatal("native preview created confirmation or wrote data")
	}
	a.role = "user"
	a.permissions = []string{"*", "ai:webui:use"}
	read("hhc_backend_preview", preview("legal.inspect", map[string]string{"scope": "common"}), false)
	for key, session := range a.g.sessions {
		session.role = "user"
		a.g.sessions[key] = session
	}
	list, err := c.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 0 {
		t.Fatal("backend available to non-admin")
	}
}

func TestNativeMCPWorker(t *testing.T) {
	a := setupSplit(t)
	a.g.desk.slots = make(chan struct{}, 2)
	id := a.enqueue()
	c := nativeTestSession(t, a.g, "local")
	if raw := nativeTestCall(t, c, "windows_split_jobs", map[string]string{}, true); !strings.Contains(raw, id) || !strings.Contains(raw, "queued") || strings.Contains(raw, "actor") || strings.Contains(raw, "session") {
		t.Fatal("native employee jobs output")
	}
	a.change(func(j *splitJob) { j.Actor = strings.Repeat("f", 64) })
	if raw := nativeTestCall(t, c, "windows_split_jobs", map[string]string{}, true); raw != "[]" {
		t.Fatal("another admin job exposed")
	}
}

func TestNativeMCPApproval(t *testing.T) {
	a := agentSetup(t)
	a.g.desk = &desk{slots: make(chan struct{}, 4)}
	a.handle = func(r *http.Request) string {
		if r.Method != "POST" || r.URL.Path != "/api/admin/content/news" || r.Header.Get("Idempotency-Key") == "" {
			t.Error("unexpected backend write contract")
		}
		a.writes.Add(1)
		return `{"data":{"id":"fixture-created","status":"draft"}}`
	}
	args := map[string]any{"operation": "news.create", "values": map[string]string{"title": "測試", "body": "內容", "date": "2026-12-27"}}
	const name = "hhc_backend_execute"
	manual := nativeTestSession(t, a.g, "local", &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
	start := func() string {
		t.Helper()
		result, err := manual.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result == nil || result.IsError || !result.NeedsInput() || result.RequestState == "" {
			t.Fatalf("expected native elicitation: %v", err)
		}
		request, ok := result.InputRequests["confirm"].(*mcp.ElicitParams)
		if !ok || !strings.Contains(request.Message, "測試") || !strings.Contains(request.Message, "內容") || request.Mode != "form" {
			t.Fatal("missing exact write preview")
		}
		return result.RequestState
	}
	respond := func(ticket string, response *mcp.ElicitResult, input any, success bool) {
		t.Helper()
		result, err := manual.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: input, RequestState: ticket, InputResponses: mcp.InputResponseMap{"confirm": response}})
		if (err == nil && result != nil && !result.IsError && !result.NeedsInput()) != success {
			t.Fatalf("continuation expected result %t, error: %v", success, err)
		}
	}
	approve := &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}
	respond("", approve, args, false)
	respond("forged", approve, args, false)
	state := start()
	if a.writes.Load() != 0 {
		t.Fatal("unconfirmed backend write")
	}
	respond(state, approve, map[string]any{"operation": "news.create", "values": map[string]string{"title": "改變", "body": "內容", "date": "2026-12-27"}}, false)
	respond(state, approve, args, false)
	respond(start(), &mcp.ElicitResult{Action: "decline"}, args, true)
	respond(start(), &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": false}}, args, true)
	if a.writes.Load() != 0 {
		t.Fatal("modified or declined backend write")
	}
	var elicited atomic.Int32
	auto := nativeTestSession(t, a.g, "local", &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if !strings.Contains(req.Params.Message, "測試") || a.writes.Load() != 0 {
			t.Error("unexpected native confirmation preview or premature write")
		}
		elicited.Add(1)
		return approve, nil
	}})
	result := nativeTestCall(t, auto, name, args, true)
	if elicited.Load() != 1 || a.writes.Load() != 1 || !strings.Contains(result, "summary") {
		t.Fatal("native SDK did not complete exactly one confirmed write")
	}
	state = start()
	respond(state, approve, args, true)
	respond(state, approve, args, false)
	if a.writes.Load() != 2 {
		t.Fatal("approval replayed")
	}
	state = start()
	a.role = "user"
	a.permissions = []string{"*", "ai:webui:use"}
	respond(state, approve, args, false)
	if a.writes.Load() != 2 {
		t.Fatal("revoked admin executed write")
	}
}

func TestNativeMCPWorkerApproval(t *testing.T) {
	a := setupSplit(t)
	a.g.desk.slots = make(chan struct{}, 2)
	const source = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var approve atomic.Bool
	var elicited atomic.Int32
	c := nativeTestSession(t, a.g, "local", &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if !strings.Contains(req.Params.Message, source) {
			t.Error("worker confirmation omitted source")
		}
		elicited.Add(1)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": approve.Load()}}, nil
	}})
	count := func(want int) {
		t.Helper()
		var n int
		if err := a.db.QueryRow("SELECT count(*) FROM ai_worker_job").Scan(&n); err != nil || n != want {
			t.Fatalf("expected %d submitted jobs", want)
		}
	}
	args := map[string]string{"source_id": source}
	nativeTestCall(t, c, "windows_split_submit", args, true)
	count(0)
	approve.Store(true)
	if raw := nativeTestCall(t, c, "windows_split_submit", args, true); !strings.Contains(raw, "job_id") {
		t.Fatal("missing worker receipt")
	}
	count(1)
	if raw := nativeTestCall(t, c, "windows_split_jobs", map[string]string{}, true); !strings.Contains(raw, source) || !strings.Contains(raw, "queued") {
		t.Fatal("missing worker status")
	}
	if elicited.Load() != 2 {
		t.Fatal("native SDK did not ask for each submission")
	}
}
