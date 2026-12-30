package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

const accountBase = "https://account.alive.org.tw/api/account/v1"
const sid = "__Host-hhc-chat"
const loginPath = "/hhc/callback"
const webuiLocal = "http://127.0.0.1:8080"
const trustedUser = "X-Staff-Email"
const trustedRole = "X-Staff-Role"

const uiOrigin = "https://ai.alive.org.tw"

type accessSession struct {
	links                                           *personalLinks
	expiry                                          time.Time
	state, verifier, access, user, role, localToken string
}
type accessGate struct {
	uploading      atomic.Bool
	subagents      bool
	nativeOIDC     *nativeMCPConfig
	nativeRuns     map[string]*nativeRunGrant
	worker         *workerQueue
	mcp            *mcpRegistry
	memory         memoryState
	policy         policyLogin
	policySource   func(context.Context, policySpec) (string, error)
	seedMu         sync.Mutex
	seeded         bool
	polls          pollingSessions
	proposals      agentProposals
	desk           *desk
	nas            *nasWorkspace
	nasRW          *nasRWCore
	origin, secret string
	initial        bool
	client         *http.Client
	backend        http.Handler
	mu             sync.Mutex
	sessions       map[string]accessSession
	renewals       map[string]renewal
}

func opaque() string {
	var value [32]byte
	rand.Read(value[:])
	return base64.RawURLEncoding.EncodeToString(value[:])
}
func (g *accessGate) store(w http.ResponseWriter, s accessSession) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	pending := 0
	for k, v := range g.sessions {
		if !v.expiry.After(time.Now()) {
			delete(g.sessions, k)
			delete(g.renewals, k)
		} else if v.state != "" {
			pending++
		}
	}
	if (s.state != "" && pending >= 512) || (s.state == "" && len(g.sessions)-pending >= 2048) {
		return false
	}
	key := opaque()
	if s.access != "" && g.mcp != nil {
		s.links = &personalLinks{}
	}
	g.sessions[key] = s
	// The live handle is a browser-session cookie. Only the server clock
	// and a fresh Account authorization can keep the session alive.
	cookie := chatCookie(key)
	if s.state != "" {
		cookie.Expires = s.expiry
	}
	http.SetCookie(w, cookie)
	return true
}
func (g *accessGate) session(r *http.Request, consume bool) accessSession {
	c, err := r.Cookie(sid)
	if err != nil {
		return accessSession{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	v := g.sessions[c.Value]
	if consume || !v.expiry.After(time.Now()) {
		delete(g.sessions, c.Value)
		delete(g.renewals, c.Value)
		if g.nas != nil {
			g.nas.revoke(c.Value)
		}
	}
	if !v.expiry.After(time.Now()) {
		return accessSession{}
	}
	return v
}
func (g *accessGate) read(req *http.Request, obj any) bool {
	res, err := g.client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	return res.StatusCode == 200 && err == nil && len(b) <= 65536 && json.Unmarshal(b, obj) == nil
}
func (g *accessGate) profile(ctx context.Context, access string) (string, string) {
	user, role, _ := g.identity(ctx, access)
	return user, role
}
func (g *accessGate) identity(ctx context.Context, access string) (string, string, displayProfile) {
	req, _ := http.NewRequestWithContext(ctx, "GET", accountBase+"/me", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	var p struct {
		ID, Nickname, Email string
		Avatar              string `json:"avatar_url"`
		Verified            bool   `json:"is_email_verified"`
		Active              bool   `json:"is_active"`
		Roles, Permissions  []string
	}
	if !g.read(req, &p) || !p.Active {
		return "", "", displayProfile{}
	}
	id, e := uuid.Parse(p.ID)
	if e != nil || id == uuid.Nil {
		return "", "", displayProfile{}
	}
	// Stable synthetic address. Never pass an Account profile or bearer to WebUI.
	user := id.String() + "@staff.invalid"
	display := displayProfile{user: user, avatar: accountAvatar(p.Avatar), name: strings.TrimSpace(p.Nickname)}
	if p.Verified {
		display.email = strings.TrimSpace(p.Email)
	}
	if display.name == "" {
		display.name = display.email
	}
	if display.name == "" {
		display.name = "HHC 同工"
	}
	if slices.Contains(p.Roles, "admin") {
		return user, "admin", display
	}
	if !g.initial && slices.Contains(p.Permissions, "ai:webui:use") {
		return user, "user", display
	}
	return user, "", display
}
func (g *accessGate) callback(w http.ResponseWriter, r *http.Request) bool {
	v := g.session(r, false)
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || v.verifier == "" || v.state == "" || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("state") != v.state || q.Get("code") == "" || q.Has("error") {
		return false
	}
	// Consume only the matching login challenge. A replay after sign-in
	// carries the active session cookie and must not sign the user out.
	if g.session(r, true).state != v.state {
		return false
	}
	next, ok := g.exchange(r, v, q)
	return ok && g.store(w, next)
}
func (g *accessGate) exchange(r *http.Request, v accessSession, q url.Values) (accessSession, bool) {
	start := time.Now()
	form := url.Values{"client_id": {"hhc-webui"}, "client_secret": {g.secret}, "code_verifier": {v.verifier}, "code": {q.Get("code")}, "grant_type": {"authorization_code"}, "redirect_uri": {g.origin + loginPath}}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", accountBase+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var grant struct {
		Access string `json:"access_token"`
		TTL    int    `json:"expires_in"`
		Kind   string `json:"token_type"`
	}
	if !g.read(req, &grant) || grant.Access == "" || grant.TTL <= 0 || grant.Kind != "Bearer" {
		return accessSession{}, false
	}
	user, role := g.profile(r.Context(), grant.Access)
	if role == "" || (v.user != "" && (v.user != user || v.role != role)) {
		return accessSession{}, false
	}
	// Synchronize trusted role even when an older browser WebUI token still
	// exists. A failed downgrade must not revive the previous admin session.
	if g.initial && !g.seedChat(r.Context()) {
		return accessSession{}, false
	}
	localToken := g.syncRole(r.Context(), user, "user")
	if localToken == "" {
		return accessSession{}, false
	}
	return accessSession{links: v.links, access: grant.Access, localToken: localToken, user: user, role: role, expiry: start.Add(time.Duration(min(900, grant.TTL)) * time.Second)}, true
}
func (g *accessGate) syncRole(ctx context.Context, user, role string) string {
	req, _ := http.NewRequestWithContext(ctx, "POST", webuiLocal+"/api/v1/auths/signin", strings.NewReader(`{"email":"","password":""}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(trustedUser, user)
	req.Header.Set(trustedRole, role)
	var signed struct{ Email, Role, Token string }
	if !g.read(req, &signed) || signed.Email != user || signed.Role != role {
		return ""
	}
	return signed.Token
}

func (g *accessGate) currentRole(ctx context.Context, v accessSession) bool {
	_, ok := g.localUser(ctx, v)
	return ok
}
func (g *accessGate) localUser(ctx context.Context, v accessSession) (string, bool) {
	id, _, _, ok := g.localProfile(ctx, v)
	return id, ok
}
func (g *accessGate) localProfile(ctx context.Context, v accessSession) (string, bool, bool, bool) {
	req, _ := http.NewRequestWithContext(ctx, "GET", webuiLocal+"/api/v1/auths/", nil)
	req.Header.Set("Authorization", "Bearer "+v.localToken)
	req.Header.Set(trustedUser, v.user)
	req.Header.Set(trustedRole, "user")
	var local struct {
		ID, Email, Role string
		Permissions     struct {
			Chat struct {
				Enforced   *bool `json:"temporary_enforced"`
				FileUpload bool  `json:"file_upload"`
				Share      *bool
			}
		}
	}
	ok := v.localToken != "" && g.read(req, &local) && local.Email == v.user && local.Role == "user"
	chat := local.Permissions.Chat
	return local.ID, ok && local.ID != "" && chat.Enforced != nil && !*chat.Enforced && chat.Share != nil && !*chat.Share, chat.FileUpload, ok
}

// Account owns all provisioning and connection settings. Permit only
// sign-out and the session read under the local auth router.
var ephemeralRun = regexp.MustCompile(`^/api/v1/(?:runs/[0-9a-zA-Z_-]+/cancel|chats/(?:temporary|local):[a-zA-Z0-9_-]+(?::[a-f0-9-]+)?/runs/(?:cancel|resume))$`)

func blockedManagement(method, path string) bool {
	if method != "GET" && method != "HEAD" {
		if method != "POST" {
			return true
		}
		switch path {
		case "/api/v1/auths/signout", pollingPath, "/api/chat/completions", "/api/v1/chat/completions":
			return false
		default:
			return !ephemeralRun.MatchString(path)
		}
	}
	if strings.HasPrefix(path, "/api/v1/auths") {
		return method != "GET" || path != "/api/v1/auths/"
	}
	for _, prefix := range []string{"/priv", "/admin", "/workspace", "/api/v1/skills", "/api/v1/automations", "/api/v1/tool_servers", "/api/v1/terminal", "/api/v1/code", "/api/v1/notes", "/api/v1/evaluations", "/api/v1/groups", "/api/v1/channels", "/api/v1/teams", "/openai", "/ollama", "/tether", "/api/v1/tether", "/api/v1/configs", "/api/v1/functions", "/api/v1/tools", "/api/v1/memories", "/api/v1/pipelines", "/api/v1/files", "/api/v1/knowledge", "/api/v1/retrieval"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// Account pages and proxied responses are private, no-store. Clear origin
// storage on identity changes, without blocking a redirect on a disk-cache scan.
func clearBrowserStorage(w http.ResponseWriter) {
	w.Header().Set("Clear-Site-Data", `"storage"`)
}

func nativeToolRead(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/tools/", "/api/v1/tools/id/" + nativeToolID + "/specs":
		return true
	}
	return false
}

func denyUI(w http.ResponseWriter) { http.Error(w, "Access denied", 403) }
func (g *accessGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Header.Del(nativeRunHeader)
	r.Header.Del(nativeChildHeader)
	if strings.HasPrefix(r.URL.Path, "/api/v1/subagents/") {
		denyUI(w)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if "https://"+r.Host != g.origin || r.URL.IsAbs() || (r.URL.RawPath != "" && !(nativeToolRead(r) && r.URL.RawPath == "/api/v1/tools/id/server%3Amcp%3Ahhc/specs")) || strings.ContainsAny(r.URL.Path, "\\") || strings.Contains(r.URL.Path, "..") || strings.Contains(r.URL.Path, "//") || r.Header.Get("Upgrade") != "" {
		denyUI(w)
		return
	}
	if strings.HasPrefix(r.URL.Path, workerPath) {
		g.workerDevice(w, r)
		return
	}
	if g.servePyodide(w, r) {
		return
	}
	origin := r.Header.Get("Origin")
	if (origin != "" && origin != g.origin) || (r.Method != "GET" && r.Method != "HEAD" && origin != g.origin) {
		denyUI(w)
		return
	}
	if len(r.CookiesNamed(sid)) > 1 {
		denyUI(w)
		return
	}
	if serveSiteIcon(w, r) {
		return
	}
	if signedOutPage(w, r) {
		return
	}
	if r.URL.Path == loginPath {
		if r.Method == "GET" && g.session(r, false).access != "" {
			g.finishRenewal(w, r)
			return
		}
		if r.Method != "GET" || !g.callback(w, r) {
			denyUI(w)
			return
		}
		clearBrowserStorage(w)
		http.Redirect(w, r, "/", 303)
		return
	}
	v := g.session(r, false)
	if v.access == "" {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/c/") && chatKey.MatchString(strings.TrimPrefix(r.URL.Path, "/c/")) {
			http.Redirect(w, r, "/", 303)
			return
		}
		if r.Method != "GET" || r.URL.Path != "/" {
			denyUI(w)
			return
		}
		state, verifier := opaque(), opaque()
		if !g.store(w, accessSession{expiry: time.Now().Add(5 * time.Minute), state: state, verifier: verifier}) {
			denyUI(w)
			return
		}
		http.Redirect(w, r, g.authorizationURL(state, verifier, false), 302)
		return
	}
	var display displayProfile
	var historyEnabled, uploadsEnabled bool
	// Static bundles contain no account data. All data and auth endpoints
	// re-read live permissions, with no stale cache on an outage or role change.
	if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/_app/immutable/") {
		user, role, profile := g.identity(r.Context(), v.access)
		display = profile
		localID, enabled, uploads, verified := g.localProfile(r.Context(), v)
		historyEnabled, uploadsEnabled = enabled, uploads
		display.localID = localID
		if role == "" || role != v.role || user != v.user || !verified {
			g.session(r, true)
			denyUI(w)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, nasPrefix) {
		g.nasAPI(w, r, v)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/hhc/") && !strings.HasPrefix(r.URL.Path, deskPath+"/") {
		g.workspace(w, r, v)
		return
	}
	if r.URL.Path == deskPath || strings.HasPrefix(r.URL.Path, deskPath+"/") {
		g.documents(w, r, v)
		return
	}
	binding := r.Header.Values("X-Document-Session")
	bound := len(binding) == 1 && binding[0] == tabID(r)
	if len(binding) > 0 && !bound {
		denyUI(w)
		return
	}
	if strings.TrimSuffix(r.URL.Path, "/") == settingsPath && !bound {
		denyUI(w)
		return
	}
	if bound && r.Method == "GET" && r.URL.Path == "/api/v1/auths/" {
		r = r.WithContext(context.WithValue(r.Context(), displayKey{}, display))
	}
	r.Header.Del("X-Document-Session")
	// WebUI browser mode asks for an expiry, not a bearer. Only Account
	// can issue a new session. Never rotate or extend the checked one here.
	const refresh = "/api/v1/auths/sessions/refresh/browser"
	if r.URL.Path == refresh || r.URL.Path == "/api/v1/auths/sessions/activity" {
		if !bound || r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Authorization")) != 0 || r.Header.Get("Content-Encoding") != "" {
			denyUI(w)
			return
		}
		if r.URL.Path == refresh {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]int64{"expires_at": v.expiry.Unix()})
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	var owns historyAccess
	var files *nativeFiles
	if bound && historyEnabled && len(r.Header.Values("Authorization")) == 0 {
		owns = g.historyAccess(r, v, display.localID)
		if uploadsEnabled {
			files = &nativeFiles{gate: g, request: r, session: v, owner: display.localID}
		}
	}
	if strings.HasPrefix(r.URL.Path, nativeFilesPath) {
		if !bound && historyEnabled && uploadsEnabled && len(r.Header.Values("Authorization")) == 0 {
			preview := nativeFiles{gate: g, request: r, session: v, owner: display.localID}
			if preview.preview(w) {
				return
			}
		}
		if files == nil || !files.serve(w) {
			denyUI(w)
		}
		return
	}
	if (r.URL.Path == "/api/v1/chats" || strings.HasPrefix(r.URL.Path, historyPath)) && !ephemeralRun.MatchString(r.URL.Path) {
		var childAccess []func(parent, child string) bool
		if g.subagents && owns != nil {
			childAccess = append(childAccess, func(parent, child string) bool { return g.nativeChildView(r, v, display.localID, parent, child) })
		}
		if !historyWithFiles(r, owns, files, childAccess...) {
			denyUI(w)
			return
		}
	} else if strings.HasPrefix(r.URL.Path, skillsPath+"/") {
		if !skillRequest(r, bound) {
			denyUI(w)
			return
		}
	} else if isNativeMemoryPath(r) {
		if !bound || r.URL.Path != settingsPath+"/update" && !nativeMemoryRequest(r) {
			denyUI(w)
			return
		}
	} else if r.URL.Path == "/api/v1/configs/banners" {
		// v0.14.2 reads this list for the chat home screen. Leave the
		// administrator config router and the banner update verb closed.
		if !bound || r.Method != "GET" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.Header.Values("Authorization")) != 0 {
			denyUI(w)
			return
		}
	} else if nativeToolRead(r) {
		if !bound {
			denyUI(w)
			return
		}
	} else if !(r.Method == "GET" && skillPage(r.URL.Path)) && blockedManagement(r.Method, r.URL.Path) {
		denyUI(w)
		return
	}
	// Tabs share the admission cookie. Require API writes to also identify
	// the same WebUI account, allowing a refreshed token for that identity.
	if strings.HasPrefix(r.URL.Path, "/ws") && (r.URL.Path != pollingPath || !bound || !g.polling(r, v)) {
		denyUI(w)
		return
	}
	write := r.Method != "GET" && r.Method != "HEAD" && r.URL.Path != pollingPath
	if (write && !bound) || len(r.Header.Values("Authorization")) != 0 {
		auth := r.Header.Values("Authorization")
		if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") {
			denyUI(w)
			return
		}
		tab := v
		tab.localToken = strings.TrimPrefix(auth[0], "Bearer ")
		if tab.localToken != v.localToken && !g.currentRole(r.Context(), tab) {
			denyUI(w)
			return
		}
	}
	if r.URL.Path == settingsPath+"/update" {
		g.nativeMemorySettingsUpdate(w, r, v)
		return
	}
	if serveAvatar(w, r, display) {
		return
	}
	if path := strings.TrimSuffix(r.URL.Path, "/"); path == "/api/chat/completions" || path == "/api/v1/chat/completions" {
		policy, err := g.chatText(r.Context(), "", "")
		if err != nil {
			http.Error(w, "policy unavailable", 503)
			return
		}
		enabled := nativeFeatures{files: files, tools: true, memory: historyEnabled && g.nativeMemoryEnabled(r.Context(), v), webSearch: true,
			pythonSession: func(socket string) bool { return g.polls.ownsSocket(tabID(r), socket) },
			subagentGrant: func(parent, turn string) { g.issueNativeRun(r, v, display.localID, parent, turn) }}
		if !filterChat(r, policy, owns, func(id, text string) string { return g.personalize(r, v, id, text, false) }, enabled) {
			if files != nil && files.multipleNew {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"detail": "每則訊息可新增一個附件。請分次送出，後續看圖會使用最新一張。"})
				return
			}
			denyUI(w)
			return
		}
	}
	if g.subagents && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, historyPath) && strings.HasSuffix(r.URL.Path, "/runs/cancel") {
		g.cancelNativeRuns(r, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, historyPath), "/runs/cancel"))
	}
	if r.URL.Path == "/api/v1/auths/signout" {
		g.logout(w, r)
	}
	r.Header.Del("X-OpenWebUI-User-Email")
	r.Header.Del("X-HHC-AI-Actor")
	r.Header.Del(trustedUser)
	r.Header.Del(trustedRole)
	r.Header.Set(trustedUser, v.user)
	r.Header.Set(trustedRole, "user")
	// Bind the upstream identity to the session checked above. Browser
	// storage may still contain a different user's local WebUI credentials.
	tab := tabID(r)
	if files != nil && r.URL.Path == pollingPath && r.Method == http.MethodGet {
		// Keep a snapshot of the live Account session for the long-poll response.
		files.request = r.Clone(r.Context())
		r = r.WithContext(context.WithValue(r.Context(), pythonOwnerKey{}, files))
	}
	r.Header.Del("Cookie")
	r.Header.Set("Authorization", "Bearer "+v.localToken)
	r = r.WithContext(context.WithValue(r.Context(), workspaceKey{}, workspaceInfo{tab: tab, admin: v.role == "admin", files: g.desk != nil, nas: g.nas.admits(v), worker: g.worker != nil && v.role == "admin"}))
	g.backend.ServeHTTP(w, r)
}
func webuiAccess() error {
	origin, secret := os.Getenv("WEBUI_URL"), os.Getenv("ACCOUNT_CLIENT_SECRET")
	phase := os.Getenv("WEBUI_ADMISSION")
	ai, token := os.Getenv("HHC_AI_URL"), os.Getenv("AI_WEBUI_TOKEN")
	if !chatOrigin.MatchString(ai) || !validToken.MatchString(token) {
		return ErrUnavailable
	}
	nativeMode := os.Getenv("WEBUI_MCP_NATIVE_OIDC") == "true"
	if origin != uiOrigin || !nativeMode && (len(secret) < 32 || (phase != "bootstrap" && phase != "staff")) {
		return ErrUnavailable
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	local, _ := url.Parse(webuiLocal)
	g := &accessGate{subagents: os.Getenv("WEBUI_NATIVE_SUBAGENTS") == "true", origin: origin, secret: secret, initial: phase == "bootstrap", client: &http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, sessions: map[string]accessSession{}}
	proxy := &httputil.ReverseProxy{Transport: tr, ModifyResponse: func(res *http.Response) error {
		if pyodideAsset(res.Request) {
			return pyodideResponse(res)
		}
		if err := attachWorkspace(res); err != nil {
			return err
		}
		if res.Request.URL.Path == pollingPath && res.StatusCode == 200 {
			tab := res.Request.Context().Value(workspaceKey{}).(workspaceInfo).tab
			if !res.Request.URL.Query().Has("sid") {
				return g.polls.register(res, tab)
			}
			return g.polls.observe(res, tab)
		}
		return nil
	}, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(local)
		pr.Out.Header.Set("Accept-Encoding", "identity")
		pr.Out.Header.Del("If-None-Match")
		pr.Out.Header.Del("If-Modified-Since")
		pr.Out.Host = pr.In.Host
		pr.Out.Header.Set("X-Forwarded-Proto", "https")
		pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
		if pyodideAsset(pr.In) {
			return
		}
		pr.Out.Header.Set(trustedUser, pr.In.Header.Get(trustedUser))
		pr.Out.Header.Set(trustedRole, pr.In.Header.Get(trustedRole))
		pr.Out.Header.Set("Authorization", pr.In.Header.Get("Authorization"))
	}}
	g.backend = proxy
	g.policySource = g.publishedText
	if os.Getenv("DOCUMENT_STORAGE") != "" {
		store, master, err := storage()
		if err != nil {
			return ErrUnavailable
		}
		go store.cleanup(context.Background())
		g.desk = &desk{store: store, master: master, slots: make(chan struct{}, 2), client: &http.Client{Transport: documentTransport{base: tr, slot: make(chan struct{}, 1)}, Timeout: 50 * time.Second, CheckRedirect: g.client.CheckRedirect}, ai: ai, token: token}
	}
	reg, err := loadMCP(nativeMode)
	if err != nil {
		return err
	}
	g.mcp = reg
	if err := g.initWorker(); err != nil {
		return err
	}
	if err := g.initNAS(); err != nil {
		return err
	}
	if err := g.initNativeMCP(os.Getenv); err != nil {
		return err
	}
	if err := g.initNASRW(); err != nil {
		return err
	}
	var ingress http.Handler = gatewayOnly(g)
	bridgeHandler := g.chatBridge(ai, token, tr)
	if g.nativeOIDC != nil {
		ingress = gatewayOnly(g.nativeIngress(local, tr))
		bridgeHandler = http.HandlerFunc(g.nativeMCP)
	}
	server := http.Server{Addr: ":8081", Handler: ingress, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	bridge := http.Server{Addr: "127.0.0.1:8082", Handler: bridgeHandler, ReadHeaderTimeout: server.ReadHeaderTimeout, ReadTimeout: server.ReadTimeout, WriteTimeout: server.WriteTimeout, IdleTimeout: server.IdleTimeout, ErrorLog: server.ErrorLog}
	if g.nativeOIDC != nil {
		// Official WebUI owns streaming, downloads and WebSocket lifetimes.
		server.WriteTimeout = 0
		server.ReadTimeout = 0
	}
	stopped := make(chan error, 2)
	go func() { stopped <- bridge.ListenAndServe() }()
	go func() { stopped <- server.ListenAndServe() }()
	return <-stopped
}
