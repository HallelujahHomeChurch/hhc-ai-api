package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// In native mode the existing ACA ingress routes ordinary requests to
// upstream Open WebUI without modifying its content or auth state. Native
// file uploads are narrowly preflighted before the original request is sent.
func (g *accessGate) nativeIngress(local *url.URL, tr http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{Transport: tr, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(local)
		pr.Out.Host = pr.In.Host
		pr.SetXForwarded()
		pr.Out.Header.Set("X-Forwarded-Proto", "https")
	}}
	upload := newNativeAttachmentGuard(g)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == nativeFilesPath && r.Method == http.MethodPost:
			upload.serve(w, r, proxy)
		case path == workerPath+"claim" || path == workerPath+"report":
			if r.URL.RawPath != "" {
				denyUI(w)
				return
			}
			g.workerDevice(w, r)
		case path == nativeCredentialPath:
			g.nativeCredentialForm(w, r)
		case nativeCloudCallback(path), strings.HasPrefix(path, personalMCPCallback+"/"):
			g.nativeConnectionCallback(w, r)
		case path == "/hhc/connections/done":
			if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.RawPath != "" || r.URL.ForceQuery {
				denyUI(w)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			io.WriteString(w, `<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>授權流程結束</title><p>請關閉此分頁，回到原本的對話檢查連結狀態。</p></html>`)
		case path == "/hhc", strings.HasPrefix(path, "/hhc/"), path == "/mcp", strings.HasPrefix(path, "/mcp/"), path == "/priv", strings.HasPrefix(path, "/priv/"):
			denyUI(w)
		default:
			proxy.ServeHTTP(w, r)
		}
	})
}

func nativeCloudCallback(path string) bool {
	return path == "/hhc/connections/callback" || path == "/hhc/connections/onedrive/callback" || path == "/hhc/connections/canva/callback"
}
