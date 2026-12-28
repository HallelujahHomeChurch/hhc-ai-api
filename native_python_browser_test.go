package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// This optional offline browser fixture uses the pinned upstream frontend
// sandbox and an externally prepared, hash-verified Pyodide wheel directory.
// It needs neither a production login nor a new WebUI image.
func TestNativePythonBrowser(t *testing.T) {
	for _, name := range []string{"HHC_PYODIDE_ASSETS", "HHC_PYODIDE_UPSTREAM", "MCP_TEST_PLAYWRIGHT", "MCP_TEST_ESBUILD"} {
		if os.Getenv(name) == "" {
			t.Skip("offline browser fixture requires " + name)
		}
	}
	static := http.StripPrefix("/pyodide/", http.FileServer(http.Dir(os.Getenv("HHC_PYODIDE_ASSETS"))))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !pyodideAsset(r) || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get(trustedUser) != "" {
			t.Error("private header or nonasset passed to static upstream")
			http.Error(w, "invalid upstream request", 403)
			return
		}
		static.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ModifyResponse: pyodideResponse,
	}
	g := &accessGate{backend: proxy}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_fixture/session.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(sessionJS)
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, "<!doctype html><html><head><script src='/_fixture/session.js' data-session='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'></script></head><body>Fixture<script src='/_fixture/workspace.js' data-session='first'></script></body></html>")
		case "/_fixture/second":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<head><script src="/_fixture/session.js" data-session="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"></script></head><body><script src="/_fixture/workspace.js" data-session="second"></script></body>`)
		case "/_fixture/workspace.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(workspaceJS)
		case "/api/v1/auths/signout":
			if r.Method != "POST" || r.Header.Get("X-Document-Session") != strings.Repeat("b", 64) {
				denyUI(w)
				return
			}
			io.WriteString(w, "{}")
		case "/hhc/check":
			if r.Header.Get("X-Document-Session") != "second" {
				denyUI(w)
				return
			}
			io.WriteString(w, "{}")
		case "/_fixture/ack":
			body, err := io.ReadAll(io.LimitReader(r.Body, pythonAckLimit+1))
			if r.Method != "POST" || err != nil || !validPythonOutput(string(body)) {
				http.Error(w, "invalid Python response", 400)
				return
			}
			w.WriteHeader(204)
		default:
			g.ServeHTTP(w, r)
		}
	}))
	g.origin = "https://" + server.Listener.Addr().String()
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "native_python.browser.test.js")
	cmd.Env = append(os.Environ(), "HHC_PYODIDE_FIXTURE_ORIGIN="+server.URL)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser fixture: %v\n%s", err, output)
	} else {
		t.Log(strings.TrimSpace(string(output)))
	}
}
