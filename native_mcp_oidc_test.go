package main

import (
	"encoding/base64"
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

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

const nativeFixtureAlice = "22222222-2222-4222-8222-222222222222"
const nativeFixtureBob = "33333333-3333-4333-8333-333333333333"
const nativeFixtureSID = "44444444-4444-4444-8444-444444444444"
const nativeFixtureWebUIAlice = "55555555-5555-4555-8555-555555555555"
const nativeFixtureWebUIBob = "66666666-6666-4666-8666-666666666666"

type nativeMCPOIDCFixture struct {
	g                          *accessGate
	key, admission, alice, bob string
	revoked                    atomic.Bool
	changedRole                atomic.Bool
}

func nativeFixtureAccess(subject, session, audience, actor string, epoch int64, expires time.Time) string {
	// Only the synthetic Account responder accepts these fixture tokens.
	claims := map[string]any{
		"sub": subject, "sid": session, "typ": "access", "client_id": "hhc-webui-native",
		"aud": []string{audience}, "auth_version": epoch, "exp": expires.Unix(),
	}
	if actor != "" {
		claims["act"] = map[string]string{"sub": actor}
	}
	raw, _ := json.Marshal(claims)
	return "fixture." + base64.RawURLEncoding.EncodeToString(raw) + ".fixture"
}

func nativeFixtureReply(status int, content string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(content))}, nil
}

func setupNativeOIDCMCP(t *testing.T, g *accessGate) *nativeMCPOIDCFixture {
	t.Helper()
	f := &nativeMCPOIDCFixture{g: g, key: strings.Repeat("j", 64), admission: strings.Repeat("t", 64)}
	f.alice = nativeFixtureAccess(nativeFixtureAlice, nativeFixtureSID, "hhc-webui-native", "", 2, time.Now().Add(time.Hour))
	f.bob = nativeFixtureAccess(nativeFixtureBob, nativeFixtureSID, "hhc-webui-native", "", 2, time.Now().Add(time.Hour))
	f.g.client = &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		access := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.String() {
		case nativeUserInfoURL:
			if access != f.alice && access != f.bob || f.revoked.Load() && access == f.alice {
				return nativeFixtureReply(401, "{}")
			}
			claims, _ := nativePayload(access)
			role := "user"
			if access == f.alice && !f.changedRole.Load() {
				role = "admin"
			}
			return nativeFixtureReply(200, fmt.Sprintf(`{"sub":%q,"email":"fixture@example.test","email_verified":true,"hhc_webui_email":%q,"roles":[%q],"auth_version":2}`, claims.Sub, claims.Sub+"@staff.invalid", role))
		case webuiLocal + "/api/v1/auths/":
			cookie, err := r.Cookie("token")
			if err != nil || r.Header.Get("Authorization") != "" || len(r.Cookies()) != 1 {
				return nativeFixtureReply(401, "{}")
			}
			switch cookie.Value {
			case "native-session-alice":
				return nativeFixtureReply(200, fmt.Sprintf(`{"id":%q,"email":%q,"role":"user"}`, nativeFixtureWebUIAlice, nativeFixtureAlice+"@staff.invalid"))
			case "native-session-bob":
				return nativeFixtureReply(200, fmt.Sprintf(`{"id":%q,"email":%q,"role":"user"}`, nativeFixtureWebUIBob, nativeFixtureBob+"@staff.invalid"))
			case "native-session-alice-other-id":
				return nativeFixtureReply(200, fmt.Sprintf(`{"id":%q,"email":%q,"role":"user"}`, nativeFixtureWebUIBob, nativeFixtureAlice+"@staff.invalid"))
			default:
				return nativeFixtureReply(401, "{}")
			}
		case nativeDelegateURL:
			if access != f.alice || f.revoked.Load() || f.changedRole.Load() || r.Method != "POST" || r.Header.Get("X-HHC-Account-Service-Caller") != "hhc-webui" || r.Header.Get("X-HHC-Account-Service-Token") != f.admission {
				t.Error("unexpected delegate caller")
				return nativeFixtureReply(403, "{}")
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"version":1}` {
				t.Error("unexpected delegate arguments")
			}
			token := nativeFixtureAccess(nativeFixtureAlice, nativeFixtureSID, "hhc-api", "hhc-webui", 2, time.Now().Add(time.Minute))
			return nativeFixtureReply(200, fmt.Sprintf(`{"version":1,"access_token":%q,"token_type":"Bearer","scope":"ai:webui:admin","expires_in":60}`, token))
		default:
			t.Error("unexpected authority destination", r.URL.Host, r.URL.Path)
			return nil, ErrUnavailable
		}
	})}
	env := map[string]string{"WEBUI_MCP_NATIVE_OIDC": "true", "AI_WEBUI_NATIVE_JWT_SECRET": f.key, "AI_WEBUI_ACCOUNT_ADMISSION_TOKEN": f.admission}
	if err := g.initNativeMCP(func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *nativeMCPOIDCFixture) headers(r *http.Request, access, subject string) {
	r.Header.Set("Authorization", "Bearer "+access)
	nativeID := nativeFixtureWebUIAlice
	if subject == nativeFixtureBob {
		nativeID = nativeFixtureWebUIBob
	}
	r.Header.Set(nativeUserJWTHeader, testSignedNativeUserWithID(subject, nativeID, f.key, time.Now().Unix()))
}

func (f *nativeMCPOIDCFixture) principal(t *testing.T, access, subject string, want bool) nativeMCPPrincipal {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8082/mcp", nil)
	f.headers(r, access, subject)
	p, ok := f.g.nativeMCPPrincipal(r)
	if ok != want {
		t.Fatal("native principal mismatch", ok, want)
	}
	return p
}

func (f *nativeMCPOIDCFixture) session(t *testing.T, access, subject string, options *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "127.0.0.1:8082"
		f.g.nativeMCP(w, r)
	}))
	t.Cleanup(host.Close)
	client := &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		f.headers(r, access, subject)
		return http.DefaultTransport.RoundTrip(r)
	})}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, options).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: host.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal("native MCP session", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestNativeMCPOIDCIdentityAndWorker(t *testing.T) {
	g := &accessGate{desk: &desk{master: []byte("synthetic"), slots: make(chan struct{}, 2)}}
	f := setupNativeOIDCMCP(t, g)
	a := f.principal(t, f.alice, nativeFixtureAlice, true)
	b := f.principal(t, f.bob, nativeFixtureBob, true)
	f.principal(t, f.alice, nativeFixtureBob, false)
	f.principal(t, "legacy-token", nativeFixtureAlice, false)
	if a.session.role != "admin" || b.session.role != "user" || a.cookie == b.cookie || a.workerSession() == b.workerSession() {
		t.Fatal("native principal isolation")
	}
	r := httptest.NewRequest("POST", "http://127.0.0.1:8082/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+f.alice)
	if _, ok := g.nativeMCPPrincipal(r); ok {
		t.Fatal("unsigned native identity")
	}
	if delegated := a.delegatedAccess(t.Context()); delegated == "" || delegated == f.alice || b.delegatedAccess(t.Context()) != "" {
		t.Fatal("delegate authority")
	}
	j := splitJob{Session: a.workerSession(), Actor: g.workerActor(a.session)}
	if !a.rememberWorker(j.Session) || !g.workerAdmin(t.Context(), j) {
		t.Fatal("native worker grant")
	}
	j.Actor = g.workerActor(b.session)
	if g.workerAdmin(t.Context(), j) {
		t.Fatal("cross-user worker grant")
	}
	j.Actor = g.workerActor(a.session)
	f.changedRole.Store(true)
	if a.active(t.Context()) || g.workerAdmin(t.Context(), j) || a.delegatedAccess(t.Context()) != "" {
		t.Fatal("admin role reduction retained old grant")
	}
	f.changedRole.Store(false)
	f.revoked.Store(true)
	if a.active(t.Context()) || g.workerAdmin(t.Context(), j) {
		t.Fatal("revoked worker grant")
	}
	f.principal(t, f.alice, nativeFixtureAlice, false)
}

func TestNativeMCPOIDCNAS(t *testing.T) {
	fixture := serviceFixture(t, "user")
	f := setupNativeOIDCMCP(t, fixture.g)
	a := f.session(t, f.alice, nativeFixtureAlice, nil)
	b := f.session(t, f.bob, nativeFixtureBob, nil)
	nativeTestCall(t, a, "nas_search", map[string]string{"root": "/other", "query": "Item"}, false)
	raw := nativeTestCall(t, a, "nas_search", map[string]string{"root": "/docs", "query": "Item"}, true)
	var search struct {
		ID    string `json:"search_id"`
		Files []nasChoice
	}
	if json.Unmarshal([]byte(raw), &search) != nil || len(search.Files) != 1 {
		t.Fatal("native scope/selection")
	}
	args := map[string]string{"search_id": search.ID, "handle": search.Files[0].Handle}
	nativeTestCall(t, b, "nas_read", args, false)
	if nativeTestCall(t, a, "nas_read", args, true) != "entire\npreview" {
		t.Fatal("native RO content")
	}
	nativeTestCall(t, a, "nas_read", args, false)
	nativeTestCall(t, a, "nas_close_search", map[string]string{"search_id": search.ID}, true)
	fixture.loggedOut()
	f.revoked.Store(true)
	if _, err := a.ListTools(t.Context(), nil); err == nil {
		t.Fatal("revoked NAS identity")
	}
}

func TestNativeMCPOIDCConnections(t *testing.T) {
	store := fixtureStore(t)
	g := &accessGate{desk: &desk{slots: make(chan struct{}, 4)}}
	f := setupNativeOIDCMCP(t, g)
	binding := mcpBinding{ID: "drive", Label: "GoogleDrive", Role: "user", Skill: "hhc-shared-test12345678901234567890", Tool: "search_files", OAuth: &personalOAuth{Provider: "drive", ClientID: "fixture-app.apps.googleusercontent.com", ClientSecret: strings.Repeat("s", 35)}}
	var exchanges atomic.Int32
	g.mcp = &mcpRegistry{links: store, read: func(path string) ([]byte, error) {
		switch path {
		case mcpFile:
			return json.Marshal([]mcpBinding{binding})
		case mcpDir + "google-client-secret":
			return []byte(binding.OAuth.ClientSecret), nil
		default:
			return nil, ErrUnavailable
		}
	}, transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != driveSearch.oauth.TokenURL || r.FormValue("code") != "fixture-code" || r.FormValue("code_verifier") == "" {
			t.Error("unexpected provider request")
			return nil, ErrUnavailable
		}
		exchanges.Add(1)
		return nativeFixtureReply(200, fmt.Sprintf(`{"token_type":"Bearer","access_token":"access-fixture","refresh_token":"offline-fixture","expires_in":3600,"scope":%q}`, driveSearch.scope))
	})}
	activateFixture(t, g.mcp)
	options := &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}}
	a := f.session(t, f.alice, nativeFixtureAlice, options)
	b := f.session(t, f.bob, nativeFixtureBob, options)
	// Preserve existing saved personal tools, with no owner migration.
	key := store.personalKey(nativeFixtureAlice + "@staff.invalid")
	state, err := store.personalLoad(t.Context(), store.db, key, false)
	if err != nil {
		t.Fatal(err)
	}
	state.Servers = append(state.Servers, personalServer{ID: "fixture-private", Name: "Private fixture", URL: "https://example.invalid/mcp", Auth: "bearer", Secret: "private-key-fixture", Tools: []personalTool{{Name: "search", Description: "fixture", Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`), ReadOnly: true}}})
	if !store.personalSave(t.Context(), key, state) {
		t.Fatal("fixture save")
	}
	list, err := a.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var personalName string
	for _, tool := range list.Tools {
		if strings.HasPrefix(tool.Name, "personal_") {
			personalName = tool.Name
		}
	}
	if personalName == "" {
		t.Fatal("missing retained private tool")
	}
	other, err := b.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range other.Tools {
		if tool.Name == personalName {
			t.Fatal("cross-owner discovery")
		}
	}
	if raw := nativeTestCall(t, a, "my_mcp_list", map[string]string{}, true); !strings.Contains(raw, "Private fixture") || strings.Contains(raw, "private-key-fixture") {
		t.Fatal("personal metadata")
	}
	if raw := nativeTestCall(t, b, "my_mcp_list", map[string]string{}, true); strings.Contains(raw, "Private fixture") {
		t.Fatal("cross-owner metadata")
	}
	input := map[string]string{"id": "drive", "action": "connect"}
	result, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: "hhc_cloud_connection", Arguments: input})
	if err != nil || result == nil || result.IsError || !result.NeedsInput() {
		t.Fatalf("provider URL elicitation: %v", err)
	}
	elicit, ok := result.InputRequests["authorize"].(*mcp.ElicitParams)
	if !ok || elicit.Mode != "url" {
		t.Fatal("missing native provider URL")
	}
	u, err := url.Parse(elicit.URL)
	if err != nil || u.Host != "accounts.google.com" || u.Query().Get("state") != result.RequestState || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("provider challenge")
	}
	cb := func(path string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		g.nativeConnectionCallback(w, r)
		if w.Code != want {
			t.Fatalf("callback status %d want %d", w.Code, want)
		}
	}
	q := "?code=fixture-code&state=" + url.QueryEscape(result.RequestState)
	cb("/hhc/connections/onedrive/callback"+q, 403)
	cb(driveSearch.callback+q, 303)
	cb(driveSearch.callback+q, 403)
	if exchanges.Load() != 1 {
		t.Fatal("callback replay")
	}
	// Actual callback linked only the initiating account.
	_, linked, err := store.status(t.Context(), store.owner(nativeFixtureAlice+"@staff.invalid", binding, driveSearch))
	if err != nil || !linked {
		t.Fatal("missing account grant")
	}
	_, linked, err = store.status(t.Context(), store.owner(nativeFixtureBob+"@staff.invalid", binding, driveSearch))
	if err != nil || linked {
		t.Fatal("other account grant")
	}
	// A new confirmation cannot act against another account's configuration.
	remove := map[string]string{"id": "fixture-private", "action": "remove", "filter": ""}
	result, err = a.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_manage", Arguments: remove})
	if err != nil || !result.NeedsInput() {
		t.Fatal("remove preview", err)
	}
	approve := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}}
	resultB, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_manage", Arguments: remove, RequestState: result.RequestState, InputResponses: approve})
	if err == nil && resultB != nil && !resultB.IsError {
		t.Fatal("cross-owner removal")
	}
	resultA, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_manage", Arguments: remove, RequestState: result.RequestState, InputResponses: approve})
	if err != nil || resultA.IsError {
		t.Fatal("confirmed personal removal", err)
	}
	if raw := nativeTestCall(t, a, "my_mcp_list", map[string]string{}, true); strings.Contains(raw, "Private fixture") {
		t.Fatal("remove persistence")
	}
	// A new grant cannot complete after current eligible identity is revoked.
	newLink, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "hhc_cloud_connection", Arguments: input})
	if err != nil || !newLink.NeedsInput() {
		t.Fatal("bob connect", err)
	}
	// Test a revoked callback with alice by disconnecting her existing grant.
	gen, _, _ := store.status(t.Context(), store.owner(nativeFixtureAlice+"@staff.invalid", binding, driveSearch))
	if !store.disconnectNative(t.Context(), store.owner(nativeFixtureAlice+"@staff.invalid", binding, driveSearch), gen) {
		t.Fatal("disconnect CAS")
	}
	newA, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: "hhc_cloud_connection", Arguments: input})
	if err != nil || !newA.NeedsInput() {
		t.Fatal("alice reconnect", err)
	}
	f.revoked.Store(true)
	cb(driveSearch.callback+"?code=fixture-code&state="+url.QueryEscape(newA.RequestState), 403)
	if exchanges.Load() != 1 {
		t.Fatal("revoked callback contacted provider")
	}
}

func TestNativeMCPIngressPassthrough(t *testing.T) {
	var forwarded atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		if r.Host != "ai.alive.org.tw" || r.Header.Get("X-Forwarded-Proto") != "https" || r.Header.Get("X-HHC-WebUI-Origin") != "" || r.Header.Get("Authorization") != "Bearer fixture-native" || r.Header.Get("Cookie") != "session=fixture" || r.URL.RawQuery != "query=1" {
			t.Error("native forwarding contract")
		}
		w.Header().Set("Set-Cookie", "session=updated; Secure; HttpOnly")
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "official body")
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	g := &accessGate{}
	h := gatewayOnly(g.nativeIngress(target, http.DefaultTransport))
	req := func(path string, marker bool, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if marker {
			r.Header.Set("X-HHC-WebUI-Origin", uiOrigin)
		}
		r.Header.Set("Authorization", "Bearer fixture-native")
		r.Header.Set("Cookie", "session=fixture")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s status %d want %d", path, w.Code, want)
		}
		return w
	}
	w := req("/oauth/oidc/login/callback?query=1", true, 200)
	if w.Body.String() != "official body" || w.Header().Get("Set-Cookie") == "" {
		t.Fatal("native response rewritten")
	}
	req("/api/config?query=1", true, 200)
	req("/mcp", true, 403)
	req("/priv/v1/hidden", true, 403)
	req("/hhc/agent", true, 403)
	req("/hhc/worker/v1/claim", true, 403)
	req("/hhc/connections/callback?state=wrong", true, 403)
	req("/api/config?query=1", false, 403)
	if forwarded.Load() != 2 {
		t.Fatal("private broker path reached WebUI")
	}
}

// Verify sealed provider grants use the pre-existing owner and generation.
func TestNativeMCPCloudDisconnectCAS(t *testing.T) {
	s := fixtureStore(t)
	key := s.owner(nativeFixtureAlice+"@staff.invalid", mcpBinding{ID: "drive", OAuth: &personalOAuth{ClientID: "fixture"}}, driveSearch)
	gen, err := s.reset(t.Context(), key, true)
	if err != nil || !s.link(t.Context(), key, gen, &oauth2.Token{AccessToken: "fixture", RefreshToken: "fixture", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}, 0) {
		t.Fatal("grant fixture")
	}
	if s.disconnectNative(t.Context(), key, "wrong-generation") {
		t.Fatal("wrong generation disconnected")
	}
	if !s.disconnectNative(t.Context(), key, gen) {
		t.Fatal("exact generation failed")
	}
	if s.disconnectNative(t.Context(), key, gen) {
		t.Fatal("generation replay")
	}
}

func TestNativeMCPCredentialHandoff(t *testing.T) {
	store := fixtureStore(t)
	g := &accessGate{desk: &desk{slots: make(chan struct{}, 4)}}
	f := setupNativeOIDCMCP(t, g)
	g.mcp = &mcpRegistry{links: store, read: func(path string) ([]byte, error) {
		if path == mcpFile {
			return []byte("[]"), nil
		}
		return nil, ErrUnavailable
	}}
	options := &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}}
	a := f.session(t, f.alice, nativeFixtureAlice, options)
	b := f.session(t, f.bob, nativeFixtureBob, options)
	input := map[string]string{"name": "Fixture static", "url": "https://example.com/mcp", "auth": "api-key", "clientId": "", "scope": ""}
	const aliceCookie = "native-session-alice"
	const secret = "synthetic-secret-never-in-agent"
	start := func(args map[string]string) (string, string) {
		t.Helper()
		result, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_add", Arguments: args})
		if err != nil || result == nil || result.IsError || !result.NeedsInput() {
			t.Fatal("credential elicitation", err)
		}
		elicit, ok := result.InputRequests["credential"].(*mcp.ElicitParams)
		if !ok || elicit.Mode != "url" || !strings.HasPrefix(elicit.URL, uiOrigin+nativeCredentialPath+"?state=") || strings.Contains(elicit.URL, secret) {
			t.Fatal("credential URL")
		}
		return result.RequestState, strings.TrimPrefix(elicit.URL, uiOrigin)
	}
	callForm := func(method, path, cookie, origin string, values url.Values, want int) string {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		r := httptest.NewRequest(method, path, body)
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "token", Value: cookie})
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		g.nativeCredentialForm(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" ||
			strings.Contains(w.Body.String(), secret) {
			t.Fatalf("credential form status %d want %d", w.Code, want)
		}
		return w.Body.String()
	}
	csrf := func(html string) string {
		t.Helper()
		start := strings.Index(html, `name="csrf" value="`)
		if start < 0 {
			t.Fatal("Missing CSRF input")
		}
		value := html[start+len(`name="csrf" value="`):]
		end := strings.IndexByte(value, '"')
		if end < 1 {
			t.Fatal("Malformed CSRF")
		}
		return value[:end]
	}
	state, path := start(input)
	callForm("GET", path, "", "", nil, 403)
	callForm("GET", path, "native-session-bob", "", nil, 403)
	callForm("GET", path, "native-session-alice-other-id", "", nil, 403)
	callForm("GET", path, aliceCookie, "https://foreign.example", nil, 403)
	html := callForm("GET", path, aliceCookie, "", nil, 200)
	token := csrf(html)
	form := url.Values{"state": {state}, "csrf": {token}, "credential": {secret}}
	callForm("POST", nativeCredentialPath, aliceCookie, "https://foreign.example", form, 403)
	callForm("POST", nativeCredentialPath, aliceCookie, "", form, 403)
	callForm("POST", nativeCredentialPath, "native-session-bob", uiOrigin, form, 403)
	form.Set("csrf", "wrong")
	callForm("POST", nativeCredentialPath, aliceCookie, uiOrigin, form, 403)
	form.Set("csrf", token)
	callForm("POST", nativeCredentialPath, aliceCookie, uiOrigin, form, 303)
	callForm("POST", nativeCredentialPath, aliceCookie, uiOrigin, form, 403)
	key := store.personalKey(nativeFixtureAlice + "@staff.invalid")
	saved, err := store.personalLoad(t.Context(), store.db, key, false)
	if err != nil || len(saved.Servers) != 1 || saved.Servers[0].Secret != secret || saved.Servers[0].Auth != "api-key" || strings.Contains(string(saved.sealed), secret) {
		t.Fatal("encrypted credential handoff")
	}
	other, err := store.personalLoad(t.Context(), store.db, store.personalKey(nativeFixtureBob+"@staff.invalid"), false)
	if err != nil || len(other.Servers) != 0 {
		t.Fatal("cross-owner credential")
	}
	response := mcp.InputResponseMap{"credential": &mcp.ElicitResult{Action: "accept"}}
	wrong, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_add", Arguments: input, RequestState: state, InputResponses: response})
	if err == nil && wrong != nil && !wrong.IsError {
		t.Fatal("cross-owner continuation")
	}
	result, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: "my_mcp_add", Arguments: input, RequestState: state, InputResponses: response})
	if err != nil || result == nil || result.IsError || strings.Contains(result.Content[0].(*mcp.TextContent).Text, secret) {
		t.Fatal("credential completion", err)
	}
	// Confidential OAuth can receive its secret through the same form.
	oauth := map[string]string{"name": "Fixture OAuth", "url": "https://example.net/mcp", "auth": "oauth-confidential", "clientId": "public-client-id", "scope": ""}
	state, path = start(oauth)
	token = csrf(callForm("GET", path, aliceCookie, "", nil, 200))
	callForm("POST", nativeCredentialPath, aliceCookie, uiOrigin, url.Values{"state": {state}, "csrf": {token}, "credential": {secret}}, 303)
	saved, err = store.personalLoad(t.Context(), store.db, key, false)
	if err != nil || len(saved.Servers) != 2 || saved.Servers[1].Secret != "" || saved.Servers[1].Auth != "oauth" || saved.Servers[1].ClientSecret != secret || saved.Servers[1].connected() {
		t.Fatal("confidential OAuth credential")
	}
	// Revoked HHC grants cannot submit a previously rendered form.
	state, path = start(input)
	token = csrf(callForm("GET", path, aliceCookie, "", nil, 200))
	f.revoked.Store(true)
	callForm("POST", nativeCredentialPath, aliceCookie, uiOrigin, url.Values{"state": {state}, "csrf": {token}, "credential": {secret}}, 403)
}

func TestNativeMCPCatalogAdministration(t *testing.T) {
	store := fixtureStore(t)
	g := &accessGate{desk: &desk{slots: make(chan struct{}, 4)}}
	f := setupNativeOIDCMCP(t, g)
	drive := mcpBinding{ID: "drive", Label: "GoogleDrive", Role: "user", Skill: "hhc-shared-test12345678901234567890", Tool: "search_files", OAuth: &personalOAuth{Provider: "drive", ClientID: "fixture-app.apps.googleusercontent.com", ClientSecret: strings.Repeat("s", 35)}}
	canva := mcpBinding{ID: "canva", Label: "Canva", Role: "user", Tool: "search-designs", OAuth: &personalOAuth{Provider: "canva", ClientID: "fixture-canva-client", ClientSecret: strings.Repeat("c", 35)}}
	g.mcp = &mcpRegistry{nativeMode: true, links: store, read: func(path string) ([]byte, error) {
		switch path {
		case mcpFile:
			return json.Marshal([]mcpBinding{drive, canva})
		case mcpDir + "google-client-secret":
			return []byte(drive.OAuth.ClientSecret), nil
		case mcpDir + "canva-client-secret":
			return []byte(canva.OAuth.ClientSecret), nil
		default:
			return nil, ErrUnavailable
		}
	}}
	// Existing Google remains enabled; the newly mounted Canva profile is off.
	roles := map[string]string{fingerprint(drive): "user"}
	raw, _ := json.Marshal(roles)
	if _, err := store.db.Exec("UPDATE ai_mcp_registry SET revision=revision+1, enabled=$1", raw); err != nil {
		t.Fatal("initial registry", err)
	}
	// Omitting a legacy Skill ID is only supported by the official mode.
	legacy := &mcpRegistry{read: g.mcp.read}
	if legacy.catalog() != nil {
		t.Fatal("legacy catalog accepted missing Skill ID")
	}
	initial := g.mcp.selection(t.Context())
	if initial == nil || len(initial.roles) != 1 {
		t.Fatal("catalog fixture")
	}
	options := &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}}
	a := f.session(t, f.alice, nativeFixtureAlice, options)
	b := f.session(t, f.bob, nativeFixtureBob, options)
	const listName = "hhc_mcp_catalog"
	const configure = "hhc_mcp_configure"
	list := nativeTestCall(t, a, listName, map[string]string{}, true)
	if !strings.Contains(list, `"enabled":false,"id":"canva"`) || strings.Contains(list, canva.OAuth.ClientSecret) {
		t.Fatal("catalog metadata or secret leakage")
	}
	other, err := b.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range other.Tools {
		if tool.Name == listName || tool.Name == configure {
			t.Fatal("staff discovered catalog administration")
		}
	}
	status := nativeTestCall(t, b, "hhc_cloud_connections", map[string]string{}, true)
	if strings.Contains(status, "Canva") || !strings.Contains(status, "GoogleDrive") {
		t.Fatal("disabled cloud tool visible")
	}
	enable := map[string]string{"id": "canva", "action": "enable", "role": "user"}
	start := func(args map[string]string) string {
		t.Helper()
		result, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: configure, Arguments: args})
		if err != nil || result == nil || result.IsError || !result.NeedsInput() {
			t.Fatal("missing registry confirmation", err)
		}
		return result.RequestState
	}
	resume := func(session *mcp.ClientSession, args map[string]string, token string, want bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: configure, Arguments: args, RequestState: token, InputResponses: mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}}})
		success := err == nil && result != nil && !result.IsError && !result.NeedsInput()
		if success != want {
			t.Fatalf("registry confirmation success=%t want=%t", success, want)
		}
	}
	ticket := start(enable)
	if next := g.mcp.selection(t.Context()); next.version != initial.version || len(next.roles) != 1 {
		t.Fatal("unconfirmed registry mutation")
	}
	resume(b, enable, ticket, false)
	resume(a, map[string]string{"id": "canva", "action": "enable", "role": "admin"}, ticket, false)
	if next := g.mcp.selection(t.Context()); next.version != initial.version {
		t.Fatal("modified approval mutated registry")
	}
	ticket = start(enable)
	resume(a, enable, ticket, true)
	next := g.mcp.selection(t.Context())
	if next.version != initial.version+1 || next.roles[fingerprint(drive)] != "user" || next.roles[fingerprint(canva)] != "user" {
		t.Fatal("registry did not preserve Google or enable Canva")
	}
	resume(a, enable, ticket, false)
	status = nativeTestCall(t, b, "hhc_cloud_connections", map[string]string{}, true)
	if !strings.Contains(status, "Canva") {
		t.Fatal("enabled cloud tool unavailable")
	}
	// Existing personal links remain revocable after a platform tool is disabled.
	bobKey := store.owner(nativeFixtureBob+"@staff.invalid", canva, canva.OAuth.provider())
	gen, err := store.reset(t.Context(), bobKey, true)
	if err != nil || !store.link(t.Context(), bobKey, gen, &oauth2.Token{AccessToken: "fixture-access", RefreshToken: "fixture-refresh", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}, next.version) {
		t.Fatal("linked user fixture")
	}
	// A global admin who loses the role cannot confirm a previously previewed change.
	disable := map[string]string{"id": "canva", "action": "disable", "role": ""}
	ticket = start(disable)
	f.changedRole.Store(true)
	resume(a, disable, ticket, false)
	f.changedRole.Store(false)
	if current := g.mcp.selection(t.Context()); current.roles[fingerprint(canva)] != "user" {
		t.Fatal("revoked admin changed registry")
	}
	// A version change after preview consumes the old ticket without writing.
	ticket = start(disable)
	if _, err := store.db.Exec("UPDATE ai_mcp_registry SET revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	resume(a, disable, ticket, false)
	ticket = start(disable)
	resume(a, disable, ticket, true)
	if current := g.mcp.selection(t.Context()); len(current.roles) != 1 || current.roles[fingerprint(drive)] != "user" {
		t.Fatal("disable affected unrelated binding")
	}
	status = nativeTestCall(t, b, "hhc_cloud_connections", map[string]string{}, true)
	if !strings.Contains(status, `"enabled":false,"id":"canva","linked":true`) {
		t.Fatal("disabled personal grant could not be found for revocation")
	}
	nativeTestCall(t, b, "hhc_cloud_connection", map[string]string{"id": "canva", "action": "connect"}, false)
	disconnect := map[string]string{"id": "canva", "action": "disconnect"}
	preview, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "hhc_cloud_connection", Arguments: disconnect})
	if err != nil || preview == nil || !preview.NeedsInput() {
		t.Fatal("disabled grant revocation preview", err)
	}
	approval := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}}
	result, err := b.CallTool(t.Context(), &mcp.CallToolParams{Name: "hhc_cloud_connection", Arguments: disconnect, RequestState: preview.RequestState, InputResponses: approval})
	if err != nil || result == nil || result.IsError {
		t.Fatal("disabled grant revocation", err)
	}
	if _, linked, err := store.status(t.Context(), bobKey); err != nil || linked {
		t.Fatal("disabled grant remains linked")
	}
}
