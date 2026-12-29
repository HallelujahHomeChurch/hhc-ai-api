package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// The native agent opens a provider-owned authorization page through an MCP
// URL elicitation. Only a one-use state/PKCE challenge, bound to the verified
// HHC session and credential generation, can complete that grant.
type nativeConnectionPending struct {
	principal nativeMCPPrincipal
	path      string
	state     string
	until     time.Time
	cloud     *personalGrant
	binding   mcpBinding
	personal  *personalOAuthPending
}

func (p nativeMCPPrincipal) connectionDeadline() time.Time {
	return minTime(time.Now().Add(5*time.Minute), p.session.expiry)
}

func (g *accessGate) saveNativeConnection(p nativeConnectionPending) bool {
	c := g.nativeOIDC
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, old := range c.connections {
		sameOwner := old.principal.session.user == p.principal.session.user
		sameGrant := old.cloud != nil && p.cloud != nil && old.binding.ID == p.binding.ID ||
			old.personal != nil && p.personal != nil && old.personal.id == p.personal.id
		if !old.until.After(time.Now()) || !old.principal.present() || sameOwner && sameGrant {
			delete(c.connections, k)
		}
	}
	if len(c.connections) >= 512 || !p.until.After(time.Now()) {
		return false
	}
	c.connections[p.state] = p
	return true
}

func (g *accessGate) takeNativeConnection(state, path string) (nativeConnectionPending, bool) {
	c := g.nativeOIDC
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.connections[state]
	if !ok || p.path != path || !p.until.After(time.Now()) {
		return nativeConnectionPending{}, false
	}
	delete(c.connections, state)
	return p, true
}

func nativeConnectionURL(p nativeConnectionPending, address, message string) (*mcp.CallToolResult, error) {
	// The provider URL and PKCE state belong to the browser interaction, not
	// the language model. There is deliberately no token or URL in result text.
	return &mcp.CallToolResult{RequestState: p.state, InputRequests: mcp.InputRequestMap{"authorize": &mcp.ElicitParams{
		Mode: "url", Message: message, URL: address, ElicitationID: p.state,
	}}}, nil
}

func (g *accessGate) nativeConnectionCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if g.nativeOIDC == nil || g.mcp == nil || g.mcp.links == nil || r.Method != http.MethodGet || r.URL.RawPath != "" || err != nil || len(r.URL.RawQuery) > 8192 ||
		len(q["state"]) != 1 || len(q["code"]) != 1 || len(q["iss"]) > 1 || q.Get("state") == "" || q.Get("code") == "" || q.Has("error") {
		denyUI(w)
		return
	}
	pending, ok := g.takeNativeConnection(q.Get("state"), r.URL.Path)
	if !ok {
		denyUI(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	active := func() bool { return pending.until.After(time.Now()) && pending.principal.active(ctx) }
	if !active() {
		denyUI(w)
		return
	}
	s := g.mcp.links
	user := pending.principal.session.user
	switch {
	case pending.cloud != nil:
		b := pending.binding
		if !g.mcp.current(ctx, b) || b.OAuth == nil || agentHash(b) != pending.cloud.digest {
			denyUI(w)
			return
		}
		provider := b.OAuth.provider()
		key := s.owner(user, b, provider)
		current := func() bool {
			if !active() || !g.mcp.current(ctx, b) {
				return false
			}
			gen, linked, err := s.status(ctx, key)
			return err == nil && !linked && gen == pending.cloud.generation
		}
		cfg := provider.config(b.OAuth.ClientID, b.OAuth.ClientSecret)
		token, ok := provider.authorize(ctx, g.mcp.transport, cfg, q.Get("code"), pending.cloud.verifier, current)
		selection := g.mcp.selection(ctx)
		if !ok || selection == nil || !current() || !s.link(ctx, key, pending.cloud.generation, token, selection.version) {
			denyUI(w)
			return
		}
	case pending.personal != nil:
		key := s.personalKey(user)
		state, err := s.personalLoad(ctx, s.db, key, false)
		if err != nil || state.revision != pending.personal.revision {
			denyUI(w)
			return
		}
		server := state.find(pending.personal.id)
		if server == nil || server.OAuth == nil || server.Auth != "oauth" || server.connected() ||
			uiOrigin+r.URL.Path != personalOAuthRedirect(*server.OAuth) ||
			(server.OAuth.IssuerResponse || q.Has("iss")) && q.Get("iss") != server.OAuth.Issuer {
			denyUI(w)
			return
		}
		token, err := exchangePersonalOAuth(ctx, *server.OAuth, server.URL, q.Get("code"), pending.personal.verifier)
		if err != nil || token == nil || !active() {
			denyUI(w)
			return
		}
		server.Token = token
		if !s.personalSave(ctx, key, state) {
			denyUI(w)
			return
		}
	default:
		denyUI(w)
		return
	}
	http.Redirect(w, r, "/hhc/connections/done", http.StatusSeeOther)
}

func nativeCloudBinding(selection *mcpSelection, userRole, id string, disconnectOnly bool) (mcpBinding, bool) {
	if selection != nil {
		for _, b := range selection.profiles {
			role, enabled := selection.roles[fingerprint(b)]
			if b.ID != id || b.OAuth == nil {
				continue
			}
			if enabled && (userRole == "admin" || userRole == role) {
				b.Role, b.Revision = role, selection.revision
				return b, true
			}
			if disconnectOnly {
				// A disabled tool can retain a personal grant. Return only
				// its binding so the owner can clear the existing connection.
				b.Revision = selection.revision
				return b, true
			}
		}
	}
	return mcpBinding{}, false
}

func (g *accessGate) nativeCloudTools(server *mcp.Server, p nativeMCPPrincipal) {
	s := g.mcp.links
	server.AddTool(&mcp.Tool{Name: "hhc_cloud_connections", Title: "我的雲端連結", Description: "列出平台已開放的 OAuth 服務，以及本人現有連結（停用的工具只可解除連結）。", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		selection := g.mcp.selection(ctx)
		if selection == nil {
			return nativeMCPUnavailable()
		}
		items := []map[string]any{}
		for _, item := range selection.profiles {
			if item.OAuth == nil {
				continue
			}
			_, enabled := nativeCloudBinding(selection, p.session.role, item.ID, false)
			_, linked, err := s.status(ctx, s.owner(p.session.user, item, item.OAuth.provider()))
			if err != nil {
				return nativeMCPUnavailable()
			}
			if enabled || linked {
				items = append(items, map[string]any{"id": item.ID, "name": item.Label, "linked": linked, "enabled": enabled})
			}
		}
		return nativeBackendResult(map[string]any{"connections": items})
	})
	server.AddTool(&mcp.Tool{Name: "hhc_cloud_connection", Title: "連結或中斷雲端授權", Description: "代本人開啟提供者的 OAuth 授權頁，或確認後中斷本人連結。id 使用 hhc_cloud_connections 回傳值；action 為 connect 或 disconnect。", InputSchema: nativeMCPStringSchema(map[string]string{"id": "服務識別碼", "action": "connect 或 disconnect"})}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		args, ok := nativeStringArgs(req.Params.Arguments, "id", "action")
		if !ok {
			return nativeMCPUnavailable()
		}
		selection := g.mcp.selection(ctx)
		b, enabled := nativeCloudBinding(selection, p.session.role, args["id"], false)
		if !enabled {
			if args["action"] != "disconnect" {
				return nativeMCPUnavailable()
			}
			b, ok = nativeCloudBinding(selection, p.session.role, args["id"], true)
			if !ok {
				return nativeMCPUnavailable()
			}
		}
		provider := b.OAuth.provider()
		key := s.owner(p.session.user, b, provider)
		gen, linked, err := s.status(ctx, key)
		if err != nil {
			return nativeMCPUnavailable()
		}
		switch args["action"] {
		case "connect":
			if req.Params.RequestState != "" || linked {
				return nativeBackendResult(map[string]any{"name": b.Label, "linked": linked})
			}
			if !p.active(ctx) || !g.mcp.current(ctx, b) {
				return nativeMCPUnavailable()
			}
			gen, err = s.reset(ctx, key, true)
			if err != nil {
				return nativeMCPUnavailable()
			}
			grant := &personalGrant{generation: gen, digest: agentHash(b), state: opaque(), verifier: oauth2.GenerateVerifier(), until: p.connectionDeadline()}
			pending := nativeConnectionPending{principal: p, path: provider.callback, state: grant.state, until: grant.until, cloud: grant, binding: b}
			if !g.saveNativeConnection(pending) {
				return nativeMCPUnavailable()
			}
			cfg := provider.config(b.OAuth.ClientID, b.OAuth.ClientSecret)
			return nativeConnectionURL(pending, provider.authURL(cfg, grant), "請使用自己的 "+b.Label+" 帳號完成授權，完成後返回對話。")
		case "disconnect":
			if !linked && !enabled {
				return nativeMCPUnavailable()
			}
			if !linked {
				return nativeBackendResult(map[string]any{"name": b.Label, "linked": false})
			}
			digest := agentHash(b, gen)
			if req.Params.RequestState == "" {
				return g.nativeConfirmation(p, "cloud-disconnect:"+b.ID, "中斷本人 "+b.Label+" 的連結？", agentProposal{digest: digest})
			}
			prior, approved, valid := g.nativeConfirmed(p, "cloud-disconnect:"+b.ID, req.Params)
			if !valid || !approved || prior.digest != digest || !p.active(ctx) || !g.mcp.current(ctx, b) {
				return nativeMCPUnavailable()
			}
			if !s.disconnectNative(ctx, key, gen) {
				return nativeMCPUnavailable()
			}
			return nativeBackendResult(map[string]any{"name": b.Label, "linked": false})
		default:
			return nativeMCPUnavailable()
		}
	})
}

// Native management only takes public connection metadata. Existing stored
// credentials and connected tools are preserved. Users authorize credentials
// at the provider's own OAuth page; the model never receives a secret.
func nativeConnectionArgs(raw json.RawMessage, keys ...string) (map[string]string, bool) {
	if len(raw) == 0 || len(raw) > 8192 || !unique(json.NewDecoder(strings.NewReader(string(raw))), 0) {
		return nil, false
	}
	var data map[string]*string
	if json.Unmarshal(raw, &data) != nil || len(data) != len(keys) {
		return nil, false
	}
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if data[key] == nil {
			return nil, false
		}
		out[key] = *data[key]
	}
	return out, true
}

func (s *linkStore) disconnectNative(ctx context.Context, key []byte, generation string) bool {
	if !s.acquire(ctx) {
		return false
	}
	defer s.release()
	res, err := s.db.ExecContext(ctx, "UPDATE ai_mcp_connection SET generation=$2,sealed=NULL WHERE owner_key=$1 AND generation=$3 AND sealed IS NOT NULL", key, opaque(), generation)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

func (g *accessGate) nativePersonalManagement(server *mcp.Server, p nativeMCPPrincipal) {
	s := g.mcp.links
	key := s.personalKey(p.session.user)
	server.AddTool(&mcp.Tool{Name: "my_mcp_list", Title: "我的 MCP", Description: "列出本人已新增的 MCP、認證與連結狀態。", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		state, err := s.personalLoad(ctx, s.db, key, false)
		if err != nil {
			return nativeMCPUnavailable()
		}
		items := []map[string]any{}
		for _, item := range state.Servers {
			items = append(items, map[string]any{"id": item.ID, "name": item.Name, "url": item.URL, "auth": item.Auth, "connected": item.connected(), "tools": len(item.Tools)})
		}
		return nativeBackendResult(map[string]any{"servers": items})
	})
	server.AddTool(&mcp.Tool{Name: "my_mcp_add", Title: "新增我的 MCP", Description: "新增本人公開 HTTPS MCP，auth 為 none、oauth、oauth-confidential、bearer 或 api-key；scope 可空白。秘密請透過工具開啟的安全表單輸入，不得在聊天或參數提供。", InputSchema: nativeMCPStringSchema(map[string]string{"name": "顯示名稱", "url": "公開 HTTPS MCP 端點", "auth": "none、oauth、oauth-confidential、bearer 或 api-key", "clientId": "OAuth 公開 client ID，沒有則空白", "scope": "OAuth scope，沒有則空白"})}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		args, ok := nativeConnectionArgs(req.Params.Arguments, "name", "url", "auth", "clientId", "scope")
		if !ok {
			return nativeMCPUnavailable()
		}
		item, needsSecret, ok := nativeCredentialServer(args)
		if !ok {
			return nativeMCPUnavailable()
		}
		if needsSecret && req.Params.RequestState != "" {
			return g.nativeCredentialRequest(p, req, item, "")
		}
		state, err := s.personalLoad(ctx, s.db, key, false)
		if err != nil || len(state.Servers) >= personalLimit {
			return nativeMCPUnavailable()
		}
		if needsSecret {
			return g.nativeCredentialRequest(p, req, item, state.revision)
		}
		digest := agentHash(state.revision, args)
		if req.Params.RequestState == "" {
			return g.nativeConfirmation(p, "my-mcp-add", "新增 "+item.Name+"\n"+item.URL+"\n認證方式："+item.Auth, agentProposal{digest: digest})
		}
		prior, approved, valid := g.nativeConfirmed(p, "my-mcp-add", req.Params)
		if !valid || !approved || prior.digest != digest || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		state.Servers = append(state.Servers, item)
		if !s.personalSave(ctx, key, state) {
			return nativeMCPUnavailable()
		}
		return nativeBackendResult(map[string]any{"id": item.ID, "name": item.Name, "auth": item.Auth, "connected": item.connected()})
	})
	server.AddTool(&mcp.Tool{Name: "my_mcp_manage", Title: "管理我的 MCP", Description: "為本人已登錄的 MCP 完成 OAuth 授權、探索工具，或確認後移除。action 為 connect、discover、remove；filter 只用於 discover，可空白。", InputSchema: nativeMCPStringSchema(map[string]string{"id": "my_mcp_list 回傳的 ID", "action": "connect、discover、remove", "filter": "探索工具名稱關鍵字，可空白"})}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		args, ok := nativeConnectionArgs(req.Params.Arguments, "id", "action", "filter")
		if !ok || !personalText(args["filter"], 128) {
			return nativeMCPUnavailable()
		}
		state, err := s.personalLoad(ctx, s.db, key, false)
		if err != nil {
			return nativeMCPUnavailable()
		}
		item := state.find(args["id"])
		if item == nil {
			return nativeMCPUnavailable()
		}
		active := func() bool { return p.active(ctx) }
		current := func() bool {
			gen, exists, err := s.status(ctx, key)
			return err == nil && exists && gen == state.revision && active()
		}
		switch args["action"] {
		case "connect":
			if req.Params.RequestState != "" || item.connected() {
				return nativeBackendResult(map[string]any{"id": item.ID, "connected": item.connected()})
			}
			if item.Auth != "oauth" {
				return nativeMCPUnavailable()
			}
			release, ok := g.nativeMCPSlot()
			if !ok {
				return nativeMCPUnavailable()
			}
			defer release()
			if item.OAuth == nil {
				cfg, err := preparePersonalOAuth(ctx, item.URL, item.ClientID, item.ClientSecret, item.Scope)
				if err != nil || !current() {
					return nativeMCPUnavailable()
				}
				id := item.ID
				item.OAuth = &cfg
				item.ClientID, item.ClientSecret, item.Scope = "", "", ""
				if !s.personalSave(ctx, key, state) {
					return nativeMCPUnavailable()
				}
				state, err = s.personalLoad(ctx, s.db, key, false)
				if err != nil {
					return nativeMCPUnavailable()
				}
				item = state.find(id)
				if item == nil || item.OAuth == nil || *item.OAuth != cfg || item.connected() {
					return nativeMCPUnavailable()
				}
			}
			grant := &personalOAuthPending{id: item.ID, revision: state.revision, state: opaque(), verifier: oauth2.GenerateVerifier(), until: p.connectionDeadline()}
			address, err := personalOAuthURL(*item.OAuth, item.URL, grant.state, grant.verifier)
			redirect := strings.TrimPrefix(personalOAuthRedirect(*item.OAuth), uiOrigin)
			pending := nativeConnectionPending{principal: p, path: redirect, state: grant.state, until: grant.until, personal: grant}
			if err != nil || !current() || !g.saveNativeConnection(pending) {
				return nativeMCPUnavailable()
			}
			return nativeConnectionURL(pending, address, "請使用自己的 "+item.Name+" 帳號完成 OAuth 授權，再返回對話。")
		case "discover":
			release, ok := g.nativeMCPSlot()
			if !ok {
				return nativeMCPUnavailable()
			}
			defer release()
			ep, err := s.personalCredential(ctx, key, state.revision, item.ID, active)
			if err != nil || !current() {
				return nativeMCPUnavailable()
			}
			tools, err := discoverPersonalMCP(ctx, ep, current, strings.TrimSpace(args["filter"]))
			if err != nil || !current() {
				return nativeMCPUnavailable()
			}
			fresh, err := s.personalLoad(ctx, s.db, key, false)
			if err != nil || fresh.revision != state.revision || fresh.find(item.ID) == nil {
				return nativeMCPUnavailable()
			}
			fresh.find(item.ID).Tools = tools
			if !s.personalSave(ctx, key, fresh) {
				return nativeMCPUnavailable()
			}
			return nativeBackendResult(map[string]any{"id": item.ID, "tools": len(tools)})
		case "remove":
			digest := agentHash(state.revision, item.ID)
			purpose := "my-mcp-remove:" + item.ID
			if req.Params.RequestState == "" {
				return g.nativeConfirmation(p, purpose, "移除本人 MCP "+item.Name+"？", agentProposal{digest: digest})
			}
			prior, approved, valid := g.nativeConfirmed(p, purpose, req.Params)
			if !valid || !approved || prior.digest != digest || !current() {
				return nativeMCPUnavailable()
			}
			items := make([]personalServer, 0, len(state.Servers)-1)
			for _, v := range state.Servers {
				if v.ID != item.ID {
					items = append(items, v)
				}
			}
			state.Servers = items
			if !s.personalSave(ctx, key, state) {
				return nativeMCPUnavailable()
			}
			return nativeMCPText("已移除此 MCP。"), nil
		default:
			return nativeMCPUnavailable()
		}
	})
}
