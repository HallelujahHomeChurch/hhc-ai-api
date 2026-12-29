package main

import (
	"bytes"
	"io"
	"net/http"
	"regexp"
	"time"
)

var chatOrigin = regexp.MustCompile(`^https://hhc-ai-api\.internal\.[a-z0-9-]+\.[a-z0-9-]+\.azurecontainerapps\.io$`)

// Local only. Build a fresh request to one fixed origin, never relay browser
// or WebUI headers, cookies, redirects or upstream error bodies.
func (g *accessGate) chatBridge(origin, token string, transport http.RoundTripper) http.Handler {
	client := &http.Client{Transport: transport, Timeout: 50 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == "/mcp" {
			g.nativeMCP(w, r)
			return
		}
		if r.Host != "127.0.0.1:8082" || r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.ForceQuery || !(r.Method == "GET" && path == "/models" || r.Method == "POST" && (path == "/chat/completions" || path == "/embeddings" || path == "/automation/check" || path == "/automation/model")) {
			denyUI(w)
			return
		}
		var actor string
		var scheduled []byte
		if path == "/automation/check" || path == "/automation/model" {
			var ok bool
			actor, scheduled, ok = g.automationBridge(w, r)
			if !ok {
				return
			}
			path = "/chat/completions"
		} else if nativeChildHeaders(r) {
			p, ok := g.nativeChildPrincipal(r)
			if !ok {
				denyUI(w)
				return
			}
			actor = p.checkedActor(r.Context())
			if actor == "" {
				denyUI(w)
				return
			}
		} else if users := r.Header.Values("X-OpenWebUI-User-Email"); len(users) == 1 {
			actor = users[0]
		}
		var body io.Reader
		if scheduled != nil {
			body = bytes.NewReader(scheduled)
		} else if r.Method == "POST" {
			var raw []byte
			if path == "/chat/completions" {
				var ok bool
				raw, ok = nativeReplay(r.Body)
				if !ok {
					denyUI(w)
					return
				}
			} else {
				var err error
				raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
				if err != nil {
					denyUI(w)
					return
				}
			}
			user := actor
			if path == "/chat/completions" {
				var ok bool
				raw, ok = g.preferenceBody(raw, user)
				if !ok {
					denyUI(w)
					return
				}
			}
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, origin+uiBase+path, body)
		if err != nil {
			denyUI(w)
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if r.Method == "POST" && actor != "" {
			attachActor(req, actor, token)
		}
		res, err := client.Do(req)
		if err != nil {
			http.Error(w, "Unavailable", 502)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			http.Error(w, "Unavailable", 502)
			return
		}
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.Copy(w, res.Body)
	})
}
