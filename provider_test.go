package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azpolicy "github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		case "/v1/responses", "/v1/embeddings":
			primary.Add(1)
			if r.Host != "api.openai.com" || r.Header.Get("Authorization") != "Bearer synthetic" || r.Header.Get("api-key")+r.Header.Get("x-policy-id") != "" {
				t.Error("primary auth")
			}
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":"insufficient_quota"}}`)
		case "/openai/v1/responses", "/openai/v1/embeddings":
			secondary.Add(1)
			if r.Host != "fixture.openai.azure.com" || r.Header.Get("Authorization") != "Bearer fixture-entra" || r.Header.Get("api-key") != "" || (r.Header.Get("x-policy-id") == "synthetic") != strings.HasSuffix(r.URL.Path, "responses") {
				t.Error("Azure auth")
			}
			if strings.HasSuffix(r.URL.Path, "embeddings") {
				w.Write(vectorReply().Body)
				return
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
	cred := &fixtureIdentity{}
	s, err := configureWithCredential(func(k string) string { return env[k] }, testDB(t), cred)
	if err != nil {
		t.Fatal(err)
	}
	for work, caller := range owner {
		if work == "webui" {
			continue
		}
		id := uuid.NewString()
		send := func(resume bool) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", fixturePath(work), strings.NewReader(fixtureBody(work)))
			r.Header.Set("Authorization", "Bearer "+env["AI_"+caller+"_TOKEN"])
			r.Header.Set("X-AI-Expected-OpenAI", s.routes[work].OpenAI.Model)
			r.Header.Set("X-AI-Expected-Azure", s.routes[work].Azure.Model)
			fixtureHeaders(r, s.routes[work], work)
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
		if (work == "line" || work == "embedding") && w.Code == 409 && w.Header().Get("X-AI-Continue") == "azure" {
			w = send(true)
		}
		if w.Code != 200 || w.Header().Get("X-AI-Provider") != "azure" {
			t.Fatal(work, w.Code)
		}
	}
	if cred.calls.Load() != 8 || primary.Load() != 8 || secondary.Load() != 8 || tunnels.Load() != 8 {
		t.Fatal(primary.Load(), secondary.Load(), tunnels.Load())
	}
}
func TestProxyRequiredAndNoDirectBypass(t *testing.T) {
	c := Azure("https://fixture.openai.azure.com", "deployment", &fixtureIdentity{}, "policy")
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

type fixtureIdentity struct {
	calls atomic.Int32
	deny  bool
}

func (c *fixtureIdentity) GetToken(ctx context.Context, opts azpolicy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.calls.Add(1)
	if c.deny || len(opts.Scopes) != 1 || opts.Scopes[0] != "https://cognitiveservices.azure.com/.default" {
		return azcore.AccessToken{}, errors.New("synthetic identity failure")
	}
	return azcore.AccessToken{Token: "fixture-entra", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestManagedIdentityOnly(t *testing.T) {
	for k, v := range map[string]string{
		"AZURE_CLIENT_ID": "not-a-uuid", "AI_AZURE_API_KEY": "unexpected", "AI_AZURE_ENDPOINT": "https://fixture.openai.azure.com.example.org",
	} {
		env := configFixture()
		env[k] = v
		if _, e := configure(func(n string) string { return env[n] }, &fakeLedger{}); e == nil {
			t.Fatal("unsafe configuration accepted", k)
		}
	}
	cred := &fixtureIdentity{deny: true}
	env := configFixture()
	f := &fakeLedger{}
	s, e := configureWithCredential(func(k string) string { return env[k] }, f, cred)
	if e != nil || cred.calls.Load() != 0 {
		t.Fatal("eager token acquisition")
	}
	rt := s.routes["translation"]
	send := rt.send
	rt.send = func(ctx context.Context, p string, b []byte) (Result, error) {
		if p == "openai" {
			return Result{Status: 429, Body: []byte(`{"error":{"code":"credit_balance_exhausted"}}`)}, nil
		}
		return send(ctx, p, b)
	}
	s.routes["translation"] = rt
	w := invoke(s, "translation", env["AI_CMS_TOKEN"], body)
	if w.Code != 502 || strings.Contains(w.Body.String(), "identity failure") || cred.calls.Load() != 1 || strings.Join(f.states, ",") != "exhausted,rejected" {
		t.Fatal(w.Code, cred.calls.Load(), f.states)
	}
}
