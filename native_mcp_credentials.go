package main

import (
	"crypto/sha256"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const nativeCredentialPath = "/hhc/personal-mcp/credential"

type nativeCredentialPending struct {
	principal       nativeMCPPrincipal
	item            personalServer
	revision, state string
	until           time.Time
	csrf, browser   [32]byte
	consumed, saved bool
}

// Only connection metadata reaches this tool. The sensitive value is entered
// in a same-origin HTTPS form after verifying the official human session.
func (g *accessGate) nativeCredentialRequest(p nativeMCPPrincipal, req *mcp.CallToolRequest, item personalServer, revision string) (*mcp.CallToolResult, error) {
	c := g.nativeOIDC
	c.mu.Lock()
	defer c.mu.Unlock()
	for state, old := range c.credentials {
		if !old.until.After(time.Now()) {
			delete(c.credentials, state)
		}
	}
	if state := req.Params.RequestState; state != "" {
		pending, ok := c.credentials[state]
		if !ok || pending.principal.cookie != p.cookie || pending.principal.session.user != p.session.user {
			return nativeMCPUnavailable()
		}
		delete(c.credentials, state)
		if pending.saved {
			return nativeBackendResult(map[string]any{"id": pending.item.ID, "name": pending.item.Name, "auth": pending.item.Auth, "connected": pending.item.Auth != "oauth"})
		}
		return nativeMCPText("尚未完成認證設定；如需重試，請重新新增 MCP。"), nil
	}
	if len(c.credentials) >= 512 || revision == "" {
		return nativeMCPUnavailable()
	}
	item.Secret, item.ClientSecret = "", ""
	pending := nativeCredentialPending{principal: p, item: item, revision: revision, state: opaque(), until: p.connectionDeadline()}
	if !pending.until.After(time.Now()) {
		return nativeMCPUnavailable()
	}
	c.credentials[pending.state] = pending
	return &mcp.CallToolResult{RequestState: pending.state, InputRequests: mcp.InputRequestMap{"credential": &mcp.ElicitParams{
		Mode: "url", Message: "請在教會網站的安全表單輸入 " + item.Name + " 的認證資訊，完成後返回對話。", URL: uiOrigin + nativeCredentialPath + "?state=" + url.QueryEscape(pending.state), ElicitationID: pending.state,
	}}}, nil
}

func (g *accessGate) nativeCredentialBrowser(r *http.Request, p nativeMCPPrincipal) ([32]byte, bool) {
	var empty [32]byte
	cookies := r.CookiesNamed("token")
	if p.direct == nil || len(cookies) != 1 || len(cookies[0].Value) == 0 || len(cookies[0].Value) > 8192 ||
		len(r.Header.Values("Authorization")) != 0 || !p.active(r.Context()) {
		return empty, false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, webuiLocal+"/api/v1/auths/", nil)
	if err != nil {
		return empty, false
	}
	req.Host = strings.TrimPrefix(uiOrigin, "https://")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: "token", Value: cookies[0].Value})
	var user struct{ ID, Email, Role string }
	if !g.read(req, &user) || user.ID != p.direct.nativeUserID || user.Email != p.session.user || user.Role != p.direct.nativeUserRole || !p.active(r.Context()) {
		return empty, false
	}
	return sha256.Sum256([]byte(cookies[0].Value)), true
}

var nativeCredentialPage = template.Must(template.New("credential").Parse(`<!doctype html>
<html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
<title>MCP 認證｜哈利路亞家教會</title>
<body><main><h1>{{.Name}} 認證</h1><p>{{.URL}}</p><form method="post" action="{{.Path}}" autocomplete="off">
<input type="hidden" name="state" value="{{.State}}"><input type="hidden" name="csrf" value="{{.CSRF}}">
<label>{{.Label}} <input type="password" name="credential" required maxlength="4096" autocomplete="new-password"></label>
<button type="submit">儲存認證</button></form></main></body></html>`))

func (g *accessGate) nativeCredentialForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	c := g.nativeOIDC
	if c == nil || g.mcp == nil || g.mcp.links == nil || r.URL.RawPath != "" || r.URL.IsAbs() || len(r.Header.Values("Origin")) > 1 ||
		(r.Header.Get("Origin") != "" && r.Header.Get("Origin") != uiOrigin) {
		denyUI(w)
		return
	}
	var values url.Values
	var err error
	switch r.Method {
	case http.MethodGet:
		if len(r.URL.RawQuery) > 256 {
			denyUI(w)
			return
		}
		values, err = url.ParseQuery(r.URL.RawQuery)
		if len(values) != 1 || len(values["state"]) != 1 {
			denyUI(w)
			return
		}
	case http.MethodPost:
		if r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != uiOrigin ||
			len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || len(r.Header.Values("Content-Encoding")) != 0 {
			denyUI(w)
			return
		}
		raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		defer clear(raw)
		if e != nil {
			denyUI(w)
			return
		}
		values, err = url.ParseQuery(string(raw))
		if len(values) != 3 || len(values["state"]) != 1 || len(values["csrf"]) != 1 || len(values["credential"]) != 1 {
			denyUI(w)
			return
		}
	default:
		denyUI(w)
		return
	}
	state := values.Get("state")
	if err != nil || state == "" || len(state) > 128 {
		denyUI(w)
		return
	}
	c.mu.Lock()
	pending, ok := c.credentials[state]
	c.mu.Unlock()
	if !ok || pending.consumed || !pending.until.After(time.Now()) {
		denyUI(w)
		return
	}
	browser, ok := g.nativeCredentialBrowser(r, pending.principal)
	if !ok {
		denyUI(w)
		return
	}
	if r.Method == http.MethodGet {
		csrf := opaque()
		c.mu.Lock()
		live, exists := c.credentials[state]
		if !exists || live.consumed || !live.until.After(time.Now()) {
			c.mu.Unlock()
			denyUI(w)
			return
		}
		live.csrf, live.browser = sha256.Sum256([]byte(csrf)), browser
		c.credentials[state] = live
		c.mu.Unlock()
		label := "API Key"
		if pending.item.Auth == "bearer" {
			label = "Bearer Token"
		} else if pending.item.Auth == "oauth" {
			label = "OAuth Client Secret"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = nativeCredentialPage.Execute(w, map[string]string{"Name": pending.item.Name, "URL": pending.item.URL, "State": state, "CSRF": csrf, "Path": nativeCredentialPath, "Label": label})
		return
	}
	secret := values.Get("credential")
	if !personalText(secret, 4096) || pending.item.Auth != "oauth" && strings.TrimSpace(secret) != secret || secret == "" || values.Get("csrf") == "" || len(values.Get("csrf")) > 128 {
		denyUI(w)
		return
	}
	c.mu.Lock()
	live, exists := c.credentials[state]
	if !exists || live.consumed || !live.until.After(time.Now()) || live.browser != browser || live.csrf != sha256.Sum256([]byte(values.Get("csrf"))) {
		c.mu.Unlock()
		denyUI(w)
		return
	}
	live.consumed = true
	c.credentials[state] = live
	c.mu.Unlock()
	s := g.mcp.links
	key := s.personalKey(live.principal.session.user)
	config, err := s.personalLoad(r.Context(), s.db, key, false)
	if err != nil || config.revision != live.revision || len(config.Servers) >= personalLimit || !live.principal.active(r.Context()) {
		denyUI(w)
		return
	}
	item := live.item
	if item.Auth == "oauth" {
		item.ClientSecret = secret
	} else {
		item.Secret = secret
	}
	config.Servers = append(config.Servers, item)
	if !s.personalSave(r.Context(), key, config) {
		denyUI(w)
		return
	}
	c.mu.Lock()
	if result, exists := c.credentials[state]; exists {
		result.saved = true
		c.credentials[state] = result
	}
	c.mu.Unlock()
	http.Redirect(w, r, "/hhc/connections/done", http.StatusSeeOther)
}

// Assemble exactly the existing legacy registration shape using public
// metadata. A validation sentinel never leaves this function or gets stored.
func nativeCredentialServer(args map[string]string) (personalServer, bool, bool) {
	data := map[string]json.RawMessage{}
	auth := args["auth"]
	needsSecret := auth == "bearer" || auth == "api-key" || auth == "oauth-confidential"
	for key, value := range args {
		if key == "auth" && value == "oauth-confidential" {
			value = "oauth"
		}
		data[key], _ = json.Marshal(value)
	}
	data["secret"], data["clientSecret"], data["action"], data["revision"] = json.RawMessage(`""`), json.RawMessage(`""`), json.RawMessage(`"add"`), json.RawMessage(`""`)
	if auth == "bearer" || auth == "api-key" {
		data["secret"] = json.RawMessage(`"validation-placeholder"`)
	} else if auth == "oauth-confidential" {
		data["clientSecret"] = json.RawMessage(`"validation-placeholder"`)
		if args["clientId"] == "" {
			return personalServer{}, false, false
		}
	}
	item, ok := personalServerFrom(data)
	item.Secret, item.ClientSecret = "", ""
	return item, needsSecret, ok
}
