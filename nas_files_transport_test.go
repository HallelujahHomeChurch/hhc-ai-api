package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNASFilesHandshakeBeforeForm(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NAS_FILES_RELAY_IP", "")
	t.Setenv("NAS_RELAY_IP", "10.0.0.9")
	if tr, err := newNASFileTransport(); tr != nil || err == nil {
		t.Fatal("fell back to readiness endpoint")
	}
	server, ca, _ := relayFixture(t, nasFilesName)
	_, client, key := relayFixture(t, "hhc-nas-files")
	dir := t.TempDir()
	for name, content := range map[string][]byte{"server-ca.pem": ca, "client.pem": client, "client.key": key} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	clients := x509.NewCertPool()
	if !clients.AppendCertsFromPEM(client) {
		t.Fatal("client")
	}
	var hits, dials atomic.Int32
	start := func(mode tls.ClientAuthType) *httptest.Server {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if len(r.TLS.VerifiedChains) == 0 || r.Method != "POST" || r.RequestURI != "/webapi/entry.cgi" || r.Host != nasFilesName+":15444" || r.FormValue("method") != "login" {
				t.Error("unexpected form")
			}
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(307)
		}))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: mode, ClientCAs: clients}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv
	}
	oneWay := start(tls.NoClientCert)
	mutual := start(tls.RequireAndVerifyClientCert)
	tr, err := nasRelayTransport(nasFilesName, "10.0.0.9", dir, func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "10.0.0.9:15444" {
			t.Error("unexpected destination")
		}
		dest := oneWay
		if dials.Add(1) == 2 {
			dest = mutual
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", dest.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	files := nasFileTransport{tr}
	for _, target := range []string{nasFilesURL + "?q=x", nasFilesURL + "/other", strings.Replace(nasFilesURL, nasFilesName, "other.invalid", 1), strings.Replace(nasFilesURL, "https", "http", 1), "https://" + nasFilesName + ":15444/ready", "method", "host"} {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", nasFilesURL, strings.NewReader("dummy"))
		switch target {
		case "method":
			req.Method = "GET"
		case "host":
			req.Host = "other.invalid"
		default:
			req, _ = http.NewRequestWithContext(t.Context(), "POST", target, strings.NewReader("dummy"))
		}
		if _, err := files.RoundTrip(req); err == nil || dials.Load() != 0 {
			t.Fatal("unexpected connection")
		}
	}
	for i, want := range []int32{0, 1, 1} {
		s, err := loginNAS(t.Context(), files, "/docs", "tab", "fake", "synthetic", "", time.Now().Add(time.Minute), func(context.Context) bool { return true })
		if s != nil || err != ErrUnavailable || hits.Load() != want || int(dials.Load()) != i+1 {
			t.Fatalf("attempt %d got %d forms after %d connections", i, hits.Load(), dials.Load())
		}
	}
}
