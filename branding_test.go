package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSiteBranding(t *testing.T) {
	for _, route := range []string{"/favicon.ico", "/static/favicon.ico", "/static/favicon.png", "/static/favicon-96x96.png", "/static/favicon.svg", "/static/apple-touch-icon.png"} {
		g := &accessGate{origin: uiOrigin}
		r := httptest.NewRequest(http.MethodGet, route+"?v="+iconVersion, nil)
		r.Header.Set("X-HHC-WebUI-Origin", uiOrigin)
		w := httptest.NewRecorder()
		gatewayOnly(g).ServeHTTP(w, r)
		if w.Code != 200 || w.Body.Len() == 0 || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("favicon %s: %d", route, w.Code)
		}
		switch w.Header().Get("Content-Type") {
		case "image/x-icon":
			sum := sha256.Sum256(w.Body.Bytes())
			if hex.EncodeToString(sum[:]) != "6c5ed2f56a8e612ce5de8293720408b477b78d36446eec6642a29c6f3513ba93" {
				t.Fatal("favicon differs from the church website")
			}
		case "image/png":
			if _, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
				t.Fatal(err)
			}
		case "image/svg+xml":
			if !strings.HasPrefix(w.Body.String(), `<svg xmlns="http://www.w3.org/2000/svg"`) {
				t.Fatal("invalid svg")
			}
		default:
			t.Fatal("unexpected content type")
		}
	}
	ctx := context.WithValue(context.Background(), workspaceKey{}, workspaceInfo{tab: strings.Repeat("a", 64)})
	for _, route := range []string{"/", "/api/config"} {
		r := httptest.NewRequest(http.MethodGet, uiOrigin+route, nil).WithContext(ctx)
		kind, input := "text/html", `<html><head><title>Open WebUI</title><link href="/static/favicon.png" rel="icon"></head><body>Open WebUI</body></html>`
		if route == "/api/config" {
			kind, input = "application/json", `{"name":"Open WebUI","features":{"enable_memories":true},"status":true}`
		}
		res := &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(input))}
		if err := attachWorkspace(res); err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		if route == "/api/config" {
			var config struct {
				Name     string
				Features map[string]bool
				Status   bool
			}
			if json.Unmarshal(raw, &config) != nil || config.Name != siteTitle || !config.Features["enable_memories"] || !config.Status {
				t.Fatal("native config changed outside the title")
			}
		} else if !strings.Contains(string(raw), "<title>"+siteTitle+"</title>") || !strings.Contains(string(raw), "favicon.png?v="+iconVersion) || !strings.Contains(string(raw), "<body>Open WebUI</body>") {
			t.Fatal("shell branding")
		}
	}
}
