package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestNASPageBoundary(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		f := serviceFixture(t, role)
		open := func(path string, code int) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", path, nil)
			r.Host = strings.TrimPrefix(uiOrigin, "https://")
			r.AddCookie(&http.Cookie{Name: sid, Value: nasTestCookie})
			w := httptest.NewRecorder()
			f.g.ServeHTTP(w, r)
			if w.Code != code {
				t.Fatalf("%s %s: %d", role, path, w.Code)
			}
			return w
		}
		a, b := open("/hhc/nas", 200), open("/hhc/nas", 200)
		h := a.Header()
		csp := h.Get("Content-Security-Policy")
		if csp == b.Header().Get("Content-Security-Policy") || h.Get("Cache-Control") != "private, no-store" ||
			!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "form-action 'none'") ||
			!strings.Contains(csp, "script-src 'nonce-") || strings.Contains(csp, "unsafe-") ||
			h.Get("Cross-Origin-Opener-Policy") != "same-origin" {
			t.Fatal("page isolation")
		}
		for _, term := range []string{"@@", "<script src", "sessionStorage", "localStorage", "innerHTML", "/api/chat", "/hhc/files", "/docs/", "synthetic"} {
			if strings.Contains(a.Body.String(), term) {
				t.Fatalf("unexpected page content %s", term)
			}
		}
		open("/hhc/nas?key=example", 403)
		f.g.nas = nil
		open("/hhc/nas", 403)
	}
}

// Opt in with a local Playwright installation. Only loopback and synthetic
// account, NAS and conversion fixtures are used.
func TestNASReaderBrowser(t *testing.T) {
	if os.Getenv("NAS_TEST_PLAYWRIGHT") == "" {
		t.Skip("local browser fixture")
	}
	for _, role := range []string{"user", "admin", "personal"} {
		var f *nasFixture
		if role == "personal" {
			f = setupNAS(t, "admin")
		} else {
			f = serviceFixture(t, role)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && r.Header.Get("Origin") != "http://"+r.Host {
				denyUI(w)
				return
			}
			r.Host = strings.TrimPrefix(uiOrigin, "https://")
			if r.Method == "POST" {
				r.Header.Set("Origin", uiOrigin)
			}
			r.AddCookie(&http.Cookie{Name: sid, Value: nasTestCookie})
			f.g.ServeHTTP(w, r)
		}))
		cmd := exec.Command("node", "nas.browser.test.js", server.URL, role)
		out, err := cmd.CombinedOutput()
		server.Close()
		if err != nil || f.converted.Load() != 1 {
			t.Fatalf("browser %s: %s %v", role, out, err)
		}
	}
}
