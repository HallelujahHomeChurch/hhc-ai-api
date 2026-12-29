package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

//go:embed session.js
var sessionJS []byte

//go:embed workspace.js
var workspaceJS []byte

//go:embed agent.js
var agentJS []byte

// The fixed marker survives ACA host rewriting. It is a routing check, never
// proof of identity. Every request still requires Account admission.
func gatewayOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("X-HHC-WebUI-Origin")
		if len(values) != 1 || values[0] != uiOrigin {
			denyUI(w)
			return
		}
		r.Header.Del("X-HHC-WebUI-Origin")
		r.Host = strings.TrimPrefix(uiOrigin, "https://")
		next.ServeHTTP(w, r)
	})
}
func tabID(r *http.Request) string {
	c, err := r.Cookie(sid)
	if err != nil {
		return ""
	}
	h := sha256.Sum256([]byte("desk:" + c.Value))
	return hex.EncodeToString(h[:])
}

type workspaceKey struct{}
type workspaceInfo struct {
	tab                       string
	admin, files, nas, worker bool
}

// Attach only to the trusted SPA shell. Never inject credentials into
// downloadable/embedded content or let an intermediary cache an account page.
func attachWorkspace(res *http.Response) error {
	res.Header.Set("Cache-Control", "private, no-store")
	res.Header.Set("Referrer-Policy", "no-referrer")
	res.Header.Set("X-Frame-Options", "DENY")
	res.Header.Set("X-Content-Type-Options", "nosniff")
	res.Header.Del("Set-Cookie")
	res.Header.Del("Clear-Site-Data")
	res.Header.Del("Service-Worker-Allowed")
	info, ok := res.Request.Context().Value(workspaceKey{}).(workspaceInfo)
	if !ok || len(info.tab) != 64 {
		return ErrUnavailable
	}
	path := res.Request.URL.Path
	typ, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if path == "/api/v1/auths/" && res.Request.Method == "GET" && res.StatusCode == 200 && typ == "application/json" {
		if d, ok := res.Request.Context().Value(displayKey{}).(displayProfile); ok {
			return showIdentity(res, d)
		}
	}
	if path == "/api/config" && typ == "application/json" && res.StatusCode == 200 && res.Request.Method == "GET" {
		return brandConfig(res)
	}
	if path == "/api/models" && typ == "application/json" && res.StatusCode == 200 && res.Request.Method == "GET" {
		return labelModels(res)
	}
	if typ != "text/html" || res.StatusCode != 200 || res.Request.Method != "GET" {
		return nil
	}
	if path != "/" && path != "/auth" && path != "/auth/" && path != "/settings/personalization" && !skillPage(path) && path != "/automations" && !strings.HasPrefix(path, "/automations/") && !strings.HasPrefix(path, "/c/") {
		return nil
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 || !bytes.Contains(raw, []byte("</head>")) {
		return ErrUnavailable
	}
	tag := fmt.Sprintf(`<script src="/hhc/session.js" data-session="%s"></script><script defer src="/hhc/workspace.js" data-session="%s" data-admin="%t" data-files="%t" data-nas="%t" data-worker="%t"></script></head>`, info.tab, info.tab, info.admin, info.files, info.nas, info.worker)
	raw = brandShell(raw)
	raw = bytes.Replace(raw, []byte("</head>"), []byte(tag), 1)
	res.Body = io.NopCloser(bytes.NewReader(raw))
	res.ContentLength = int64(len(raw))
	res.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	res.Header.Del("ETag")
	res.Header.Del("Last-Modified")
	return nil
}
func (g *accessGate) workspace(w http.ResponseWriter, r *http.Request, v accessSession) {
	if strings.HasPrefix(r.URL.Path, personalMCPCallback+"/") && r.Method == "GET" {
		g.personalMCPAuthorization(w, r, v)
		return
	}
	if (r.URL.Path == "/hhc/connections/callback" || r.URL.Path == "/hhc/connections/onedrive/callback" || r.URL.Path == "/hhc/connections/canva/callback") && r.Method == "GET" && g.mcp != nil && v.links != nil {
		g.linkCallback(w, r, v)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		denyUI(w)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == "GET" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		switch {
		case r.URL.Path == "/hhc/nas" && g.nas.admits(v):
			serveNASPage(w, r, g.nas.ro)
		case r.URL.Path == "/hhc/connections/done" && g.mcp != nil && v.links != nil:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>授權流程結束</title><p>請關閉此分頁，回到原本的對話檢查連結狀態。</p></html>`)
		case r.URL.Path == "/hhc/session.js":
			w.Write(sessionJS)
		case r.URL.Path == "/hhc/workspace.js":
			script := workspaceJS
			if g.nas != nil && g.nas.ro != nil {
				script = bytes.Replace(script, []byte("/*NAS_RULES_ENABLED*/false"), []byte("true"), 1)
			}
			if g.mcp != nil && g.desk != nil {
				script = bytes.Replace(script, []byte("/*MCP_ENABLED*/false"), []byte("true"), 1)
			}
			if g.hasPersonalMCP() {
				script = bytes.Replace(script, []byte("/*PERSONAL_MCP_ENABLED*/false"), []byte("true"), 1)
			}
			w.Write(script)
		case r.URL.Path == "/hhc/agent.js" && v.role == "admin":
			w.Write(agentJS)
		default:
			denyUI(w)
		}
		return
	}
	if r.Method != "POST" || r.Header.Get("Origin") != g.origin || r.Header.Get("Content-Encoding") != "" || len(r.Header.Values("X-Document-Session")) != 1 || tabID(r) == "" || r.Header.Get("X-Document-Session") != tabID(r) {
		denyUI(w)
		return
	}
	switch {
	case r.URL.Path == personalMCPPath:
		g.personalMCPPanel(w, r, v)
	case r.URL.Path == "/hhc/mcp", r.URL.Path == "/hhc/mcp/admin" && v.role == "admin":
		g.mcpPanel(w, r, v)
	case r.URL.Path == "/hhc/memory" && g.desk != nil:
		g.memoryPanel(w, r, v)
	case r.URL.Path == "/hhc/usage" && v.role == "admin":
		g.usagePanel(w, r, v)
	case r.URL.Path == "/hhc/split" && v.role == "admin":
		g.splitPanel(w, r, v)
	case r.URL.Path == "/hhc/policy" && v.role == "admin":
		g.globalSettings(w, r, v)
	case r.URL.Path == "/hhc/skills/publish" && v.role == "admin":
		g.publishSkill(w, r, v)
	case r.URL.Path == "/hhc/check":
		w.Header().Set("Content-Type", "application/json")
		g.checkRenewal(w, r, v)
	case r.URL.Path == "/hhc/logout":
		g.logout(w, r)
		io.WriteString(w, "{}")
	case v.role == "admin" && strings.HasPrefix(r.URL.Path, "/hhc/agent/"):
		g.agent(w, r, v)
	default:
		denyUI(w)
	}
}
