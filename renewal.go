package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

func (g *accessGate) authorizationURL(state, verifier string, silent bool) string {
	hash := sha256.Sum256([]byte(verifier))
	args := url.Values{"client_id": {"hhc-webui"}, "redirect_uri": {g.origin + loginPath}, "scope": {"openid profile"}, "response_type": {"code"}, "state": {state}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}}
	if silent {
		args.Set("prompt", "none")
	}
	return accountBase + "/oauth/authorize?" + args.Encode()
}

type renewal struct {
	state, verifier string
	deadline        time.Time
}

// Share one challenge across tabs. Keep it separate from accessSession:
// merely requesting a challenge must not invalidate in-flight work.
func (g *accessGate) checkRenewal(w http.ResponseWriter, r *http.Request, v accessSession) {
	if r.Header.Get("X-Document-Type") != "renew" || time.Until(v.expiry) > 3*time.Minute {
		io.WriteString(w, "{}")
		return
	}
	c, err := r.Cookie(sid)
	if err != nil || len(r.Header.Values("X-Document-Type")) != 1 || len(r.Header.Values("Authorization")) != 0 {
		denyUI(w)
		return
	}
	g.mu.Lock()
	if g.sessions[c.Value] != v || !time.Now().Before(v.expiry) {
		g.mu.Unlock()
		denyUI(w)
		return
	}
	if time.Now().Before(g.renewals[c.Value].deadline) {
		g.mu.Unlock()
		io.WriteString(w, "{}")
		return
	}
	if g.renewals == nil {
		g.renewals = make(map[string]renewal)
	}
	p := renewal{opaque(), opaque(), time.Now().Add(time.Minute)}
	g.renewals[c.Value] = p
	g.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]string{"authorize": g.authorizationURL(p.state, p.verifier, true)})
}

// A silent callback never sets cookies, redirects, or renders a document.
// Consume the one-time state before the exchange. Logout always wins.
func (g *accessGate) finishRenewal(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sid)
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if err != nil || parseErr != nil || len(q["state"]) != 1 || q.Get("state") == "" {
		denyUI(w)
		return
	}
	g.mu.Lock()
	v := g.sessions[c.Value]
	p := g.renewals[c.Value]
	if v.access == "" || p.state != q.Get("state") || !time.Now().Before(p.deadline) {
		g.mu.Unlock()
		denyUI(w)
		return
	}
	p.state = ""
	g.renewals[c.Value] = p
	g.mu.Unlock()

	var next accessSession
	ok := len(q["code"]) == 1 && q.Get("code") != "" && !q.Has("error")
	if ok {
		oldID, valid := g.localUser(r.Context(), v)
		if ok = valid && oldID != ""; ok {
			proof := v
			proof.verifier = p.verifier
			next, ok = g.exchange(r, proof, q)
			if ok {
				newID, valid := g.localUser(r.Context(), next)
				ok = valid && oldID == newID
			}
		}
	}
	g.mu.Lock()
	if g.sessions[c.Value] != v || g.renewals[c.Value] != p {
		g.mu.Unlock()
		denyUI(w)
		return
	}
	delete(g.renewals, c.Value)
	now := time.Now()
	if !ok || !now.Before(p.deadline) || !now.Before(v.expiry) || !now.Before(next.expiry) {
		delete(g.sessions, c.Value)
		if g.nas != nil {
			g.nas.revoke(c.Value)
		}
	} else {
		g.sessions[c.Value] = next
	}
	g.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

const signedOut = "signed-out"

func chatCookie(value string) *http.Cookie {
	return &http.Cookie{Name: sid, Value: value, Secure: true, HttpOnly: true, Path: "/", SameSite: http.SameSiteLaxMode}
}
func (g *accessGate) logout(w http.ResponseWriter, r *http.Request) {
	g.session(r, true)
	clearBrowserStorage(w)
	cookie := chatCookie(signedOut)
	cookie.MaxAge = 90 * 24 * 3600
	http.SetCookie(w, cookie)
}

// Gateway accepts only the chat cookie. A non-secret marker prevents a
// surviving HHC SSO session from silently undoing an explicit AI sign-out.
func signedOutPage(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(sid)
	if err != nil || c.Value != signedOut {
		return false
	}
	if r.Method == "POST" && r.URL.Path == "/hhc/resume" {
		cookie := chatCookie("")
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if r.Method != "GET" || (r.URL.Path != "/" && r.URL.Path != "/auth" && r.URL.Path != "/auth/") {
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	nonce := opaque()
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'")
	fmt.Fprintf(w, `<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>已登出 AI</title><style nonce="%[1]s">body{font:1rem/1.7 system-ui;color:#213d36;background:#f7f8f7}main{margin:16vh auto;padding:1rem;max-width:26rem}button{cursor:pointer;font:inherit;background:#146457;color:white;border:none;border-radius:12px;padding:.6rem 1.2rem}a{color:#146457}</style>
<main><h1>已登出 AI</h1><p>HHC 帳號可能仍保持登入。共用電腦請另到 <a href="https://account.alive.org.tw/">HHC 帳號中心</a> 登出。</p>
<button>使用 HHC 帳號登入 AI</button><p role="status"></p></main>
<script nonce="%[1]s">document.querySelector("button").onclick=async function(){
 this.disabled=true;
 try {
  const r=await fetch("/hhc/resume",{method:"POST",redirect:"error"});
  if(r.status===204){location.replace("/");return}
 } catch {}
 this.disabled=false;
 document.querySelector("[role=status]").textContent="請重新整理後再試。";
}</script></html>`, nonce)
	return true
}
