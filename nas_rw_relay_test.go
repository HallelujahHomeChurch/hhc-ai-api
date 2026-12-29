package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

const nasRWFixturePassword = "synthetic-password-not-a-real-credential"

func rwTestHTTPRelay(t *testing.T, handler http.Handler) (*nasRWHTTPRelay, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	server, root, _ := relayFixture(t, nasRWRelayName)
	_, client, key := relayFixture(t, "hhc-nas-rw")
	for filename, value := range map[string][]byte{"server-ca.pem": root, "client.pem": client, "client.key": key} {
		if err := os.WriteFile(filepath.Join(dir, filename), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	clients := x509.NewCertPool()
	if !clients.AppendCertsFromPEM(client) {
		t.Fatal("client certificate")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.Version != tls.VersionTLS13 || len(r.TLS.PeerCertificates) != 1 || r.TLS.PeerCertificates[0].Subject.CommonName != "hhc-nas-rw" ||
			r.Method != "POST" || r.Host != nasRWRelayName+":15445" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected relay identity or endpoint")
		}
		handler.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	tr, err := nasRelayTransport(nasRWRelayName, "10.0.0.9", dir, func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "10.0.0.9:15445" {
			t.Error("unexpected relay dial", network, addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	return &nasRWHTTPRelay{tr: tr, scope: "/approved/pilot", password: func() (string, error) { return nasRWFixturePassword, nil }}, srv
}

func rwTestDecodeRequest(t *testing.T, r *http.Request) nasRWRelayRequest {
	t.Helper()
	var req nasRWRelayRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, nasRWRelayLimit+1))
	if err != nil || len(raw) > nasRWRelayLimit || !strictChatDecode(raw, &req) || req.Version != 1 || req.Password != nasRWFixturePassword || req.Path != rwFixturePath {
		t.Error("relay request shape")
	}
	return req
}

func rwSnapshotWire(s nasRWSnapshot) map[string]any {
	return map[string]any{"version": 1, "snapshot": map[string]any{"version": nasRWWire(s.Version), "content": base64.StdEncoding.EncodeToString(s.Content)}}
}

func rwResultWire(s nasRWResult) map[string]any {
	var version any
	if s.State == "verified" {
		version = nasRWWire(s.Version)
	}
	return map[string]any{"version": 1, "result": map[string]any{"state": s.State, "version": version}}
}

func TestNASRWHTTPRelayWireAndFailure(t *testing.T) {
	fixture := newRWFixture()
	fixture.set([]byte("fixture content"))
	var calls atomic.Int32
	var mode atomic.Int32
	relay, srv := rwTestHTTPRelay(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		request := rwTestDecodeRequest(t, r)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			w.Header().Set("Location", srvRedirectFixture)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		case 2:
			io.WriteString(w, strings.Repeat("x", nasRWRelayLimit+1))
			return
		case 3:
			io.WriteString(w, `{"version":1,"result":{"state":"conflict"}}`)
			return
		case 4:
			io.WriteString(w, `{"version":1,"snapshot":{"version":{"parent_id":"parent-1","file_id":"","change":"","exists":false,"size":0,"sha256":[0]},"content":""}}`)
			return
		case 5:
			io.WriteString(w, `{"version":1,"snapshot":{"version":{"parent_id":"parent-1","file_id":"","change":"","exists":false,"size":0,"sha256":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]},"content":"\n"}}`)
			return
		}
		if r.URL.Path == "/v1/inspect" {
			if request.ID != "" || request.Expected != nil || request.Content != nil {
				t.Error("inspect contained write arguments")
			}
			s, _ := fixture.inspect(r.Context(), request.Path)
			_ = json.NewEncoder(w).Encode(rwSnapshotWire(s))
			return
		}
		if r.URL.Path != "/v1/apply" || request.Expected == nil || request.Content == nil || !nativeCanonicalSubject(request.ID) {
			t.Error("apply shape")
			w.WriteHeader(400)
			return
		}
		raw, _ := json.Marshal(request.Expected)
		expected, ok := nasRWDecodeVersion(raw)
		content, e := base64.StdEncoding.Strict().DecodeString(*request.Content)
		if !ok || e != nil {
			t.Error("apply expected version or content encoding")
			w.WriteHeader(400)
			return
		}
		result, _ := fixture.apply(r.Context(), nasRWRequest{request.ID, request.Path, expected, content})
		_ = json.NewEncoder(w).Encode(rwResultWire(result))
	}))
	snapshot, err := relay.inspect(t.Context(), rwFixturePath)
	if err != nil || string(snapshot.Content) != "fixture content" {
		t.Fatal("inspect", err)
	}
	result, err := relay.apply(t.Context(), nasRWRequest{uuid.NewString(), rwFixturePath, snapshot.Version, []byte("changed")})
	if err != nil || result.State != "verified" || result.Version.Digest != sha256.Sum256([]byte("changed")) {
		t.Fatal("verified", err)
	}
	result, err = relay.apply(t.Context(), nasRWRequest{uuid.NewString(), rwFixturePath, snapshot.Version, []byte("stale")})
	if err != nil || result.State != "conflict" || result.Version != (nasRWVersion{}) {
		t.Fatal("conflict", err)
	}
	fixture.mu.Lock()
	fixture.file = nasRWSnapshot{Version: nasRWVersion{ParentID: "parent-1"}}
	fixture.mu.Unlock()
	if absent, err := relay.inspect(t.Context(), rwFixturePath); err != nil || absent.Version.Exists || absent.Version.ParentID == "" {
		t.Fatal("absent parent identity", err)
	}
	before := calls.Load()
	for _, p := range []string{"/other/pilot/fixture.txt", "/approved/pilot/../fixture.txt", "/approved/pilot/fixture.docx"} {
		if _, err := relay.inspect(t.Context(), p); err == nil {
			t.Fatal("unsafe target reached relay")
		}
	}
	if calls.Load() != before {
		t.Fatal("unsafe target contacted relay")
	}
	for _, m := range []int32{1, 2, 4, 5} {
		mode.Store(m)
		before = calls.Load()
		if _, err := relay.inspect(t.Context(), rwFixturePath); err == nil || calls.Load() != before+1 {
			t.Fatal("invalid reply or retry", m)
		}
	}
	mode.Store(3)
	if _, err := relay.apply(t.Context(), nasRWRequest{uuid.NewString(), rwFixturePath, snapshot.Version, []byte("changed")}); err == nil {
		t.Fatal("missing conflict version was accepted")
	}
	// A listener without client authentication fails at the TLS handshake.
	plain := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("missing mTLS request reached relay") }))
	plain.TLS = &tls.Config{Certificates: srv.TLS.Certificates, MinVersion: tls.VersionTLS13}
	plain.StartTLS()
	t.Cleanup(plain.Close)
	// Configure distinct valid server and client fixture material but dial the
	// unauthenticated listener. The transport must require CertificateRequest.
	dir := t.TempDir()
	// Use the actual server public certificate as a test trust root.
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.TLS.Certificates[0].Certificate[0]})
	_, cert, key := relayFixture(t, "hhc-nas-rw")
	for name, data := range map[string][]byte{"server-ca.pem": root, "client.pem": cert, "client.key": key} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := nasRelayTransport(nasRWRelayName, "10.0.0.9", dir, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, plain.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	withoutMTLS := &nasRWHTTPRelay{tr: tr, scope: relay.scope, password: relay.password}
	if _, err := withoutMTLS.inspect(t.Context(), rwFixturePath); err == nil {
		t.Fatal("missing client authentication accepted")
	}
}

const srvRedirectFixture = "https://example.invalid/redirect"
