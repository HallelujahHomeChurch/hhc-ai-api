package main

import (
	"io"
	"net/http"
	"regexp"
	"time"
)

var chatOrigin = regexp.MustCompile(`^https://hhc-ai-api\.internal\.[a-z0-9-]+\.[a-z0-9-]+\.azurecontainerapps\.io$`)

// Local only. Build a fresh request to one fixed origin, never relay browser
// or WebUI headers, cookies, redirects or upstream error bodies.
func chatBridge(origin, token string, transport http.RoundTripper) http.Handler {
	client := &http.Client{Transport: transport, Timeout: 50 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if r.Host != "127.0.0.1:8082" || r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.ForceQuery || !(r.Method == "GET" && path == "/models" || r.Method == "POST" && path == "/chat/completions") {
			denyUI(w)
			return
		}
		var body io.Reader
		if r.Method == "POST" {
			body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, origin+uiBase+path, body)
		if err != nil {
			denyUI(w)
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if users := r.Header.Values("X-OpenWebUI-User-Email"); r.Method == "POST" && len(users) == 1 {
			attachActor(req, users[0], token)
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
