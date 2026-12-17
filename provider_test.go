package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// Use real SDK transports and a local CONNECT proxy. No remote DNS or inference.
func TestSinglePrimaryAndIsolatedAzure(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "ambient")
	t.Setenv("OPENAI_BASE_URL", "https://invalid.invalid/")
	var primary, secondary, tunnels atomic.Int32
	handle := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Request-ID") != "" || r.Method != "POST" {
			t.Error("forwarded internal header or wrong verb")
		}
		switch r.URL.Path {
		case "/v1/responses":
			primary.Add(1)
			if r.Host != "api.openai.com" || r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("api-key")+r.Header.Get("x-policy-id") != "" {
				t.Error("primary auth")
			}
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":"insufficient_quota"}}`)
		case "/openai/v1/responses":
			secondary.Add(1)
			if r.Host != "fixture.openai.azure.com" || r.Header.Get("Authorization") != "" || r.Header.Get("api-key") != "secondary" || r.Header.Get("x-policy-id") != "synthetic" {
				t.Error("Azure auth")
			}
			io.WriteString(w, strings.ReplaceAll(reply, "fixture", "gpt-6.1-terra-2026-10-26"))
		default:
			t.Error("wrong path")
		}
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(handle))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels.Add(1)
		if r.Method != "CONNECT" || r.Host != "api.openai.com:443" || r.Header.Get("Authorization")+r.Header.Get("api-key") != "" {
			t.Error("unsafe tunnel")
			w.WriteHeader(403)
			return
		}
		server, err := net.Dial("tcp", upstream.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer server.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(server, client); server.Close() }()
		io.Copy(client, server)
	}))
	defer proxy.Close()
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: "example.com"}, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "fixture.openai.azure.com:443" {
			t.Error("direct connection")
			return nil, ErrUnavailable
		}
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}}
	env := configFixture()
	env["AI_OPENAI_PROXY_URL"] = proxy.URL
	s, err := configure(func(k string) string { return env[k] }, testDB(t))
	if err != nil {
		t.Fatal(err)
	}
	for work, caller := range owner {
		id := uuid.NewString()
		send := func(resume bool) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/priv/v1/"+work+"/responses", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+env["AI_"+caller+"_TOKEN"])
			r.Header.Set("X-AI-Expected-OpenAI", s.routes[work].OpenAI.Model)
			r.Header.Set("X-AI-Expected-Azure", s.routes[work].Azure.Model)
			r.Header.Set("X-Request-ID", id)
			r.Header.Set("Content-Type", "application/json")
			if resume {
				r.Header.Set("X-AI-Continue", "azure")
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			return w
		}
		w := send(false)
		if work == "line" && w.Code == 409 && w.Header().Get("X-AI-Continue") == "azure" {
			w = send(true)
		}
		if w.Code != 200 || w.Header().Get("X-AI-Provider") != "azure" {
			t.Fatal(work, w.Code)
		}
	}
	if primary.Load() != 6 || secondary.Load() != 6 || tunnels.Load() != 6 {
		t.Fatal(primary.Load(), secondary.Load(), tunnels.Load())
	}
}
func TestProxyRequiredAndNoDirectBypass(t *testing.T) {
	c := Azure("https://fixture.openai.azure.com", "deployment", "azure", "policy", nil)
	for _, v := range []string{"", "file:///", "https://user@proxy", "http://proxy/x", "https://proxy?q=1", "https://proxy/#x"} {
		if _, err := c.WithPrimary(v, "direct", "direct-model"); err == nil {
			t.Fatal("accepted invalid proxy")
		}
	}
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "CONNECT" || r.Host != "api.openai.com:443" || r.Header.Get("Authorization")+r.Header.Get("api-key") != "" {
			t.Error("unsafe tunnel")
		}
		w.WriteHeader(403)
	}))
	defer proxy.Close()
	primary, err := c.WithPrimary(proxy.URL, "direct", "direct-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = primary.send(t.Context(), "openai", []byte(body)); err == nil || calls.Load() != 1 {
		t.Fatal("expected one proxy refusal", calls.Load(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = primary.send(ctx, "openai", []byte(body)); err != context.Canceled {
		t.Fatal("cancellation lost")
	}
}
