package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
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

const discovery = `{"success":true,"data":{
"SYNO.API.Auth":{"path":"entry.cgi","minVersion":1,"maxVersion":7},
"SYNO.FileStation.List":{"path":"entry.cgi","requestFormat":"JSON","minVersion":2,"maxVersion":2},
"SYNO.FileStation.Search":{"path":"entry.cgi","requestFormat":"JSON","minVersion":2,"maxVersion":2},
"SYNO.FileStation.Download":{"path":"entry.cgi","requestFormat":"JSON","minVersion":2,"maxVersion":2}}}`

func TestNASDiscovery(t *testing.T) {
	if !validDiscovery(discovery) {
		t.Fatal("valid discovery rejected")
	}
	for _, s := range []string{strings.Replace(discovery, "true", `false,"Success":true`, 1), strings.Replace(discovery, `"JSON"`, `"xml"`, 1), discovery + "{}", strings.Replace(discovery, "true", "false", 1), strings.Replace(discovery, "true", `false,"success":true`, 1), strings.Replace(discovery, "entry.cgi", "other.cgi", 1), strings.Replace(discovery, "Download", "Unknown", 1), strings.Replace(discovery, ":7", ":5", 1), strings.Replace(discovery, ":1", ":7", 1)} {
		if validDiscovery(s) {
			t.Fatal("accepted invalid discovery")
		}
	}
}

// Temporary self-signed fixtures with distinct trust stores.
func relayFixture(t *testing.T, name string) (tls.Certificate, []byte, []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{Subject: pkix.Name{CommonName: name}, SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{name}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})
}

func TestNASRelayHandshakeDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, client, port string
		want               time.Duration
	}{
		{relayName, "client.invalid", "15443", 5 * time.Second},
		{nasFilesName, "hhc-nas-files", "15444", 5 * time.Second},
		{printHost, "hhc-print", "15446", 5 * time.Second},
		{nasRWRelayName, "hhc-nas-rw", "15445", 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			_, root, _ := relayFixture(t, tc.name)
			_, client, key := relayFixture(t, tc.client)
			for name, contents := range map[string][]byte{"server-ca.pem": root, "client.pem": client, "client.key": key} {
				if err := os.WriteFile(filepath.Join(dir, name), contents, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var observed time.Time
			tr, err := nasRelayTransport(tc.name, "10.0.0.9", dir, func(ctx context.Context, network, address string) (net.Conn, error) {
				if network != "tcp" || address != "10.0.0.9:"+tc.port {
					t.Fatal("unexpected relay destination")
				}
				var ok bool
				observed, ok = ctx.Deadline()
				if !ok {
					t.Fatal("missing handshake deadline")
				}
				return nil, ErrUnavailable
			})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, _ = tr.DialTLSContext(context.Background(), "tcp", tc.name+":"+tc.port)
			if elapsed := observed.Sub(start); elapsed < tc.want || elapsed > tc.want+time.Second {
				t.Fatalf("handshake deadline = %v, want %v", elapsed, tc.want)
			}
			parent, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			deadline, _ := parent.Deadline()
			_, _ = tr.DialTLSContext(parent, "tcp", tc.name+":"+tc.port)
			if !observed.Equal(deadline) {
				t.Fatal("extended the parent deadline")
			}
		})
	}
}

func TestNASRelay(t *testing.T) {
	dir := t.TempDir()
	server, root, _ := relayFixture(t, relayName)
	_, client, key := relayFixture(t, "client.invalid")
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("server-ca.pem", root)
	write("client.pem", client)
	write("client.key", key)
	clients := x509.NewCertPool()
	if !clients.AppendCertsFromPEM(client) {
		t.Fatal("fixture")
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	plain := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(discovery))
	}))
	plain.TLS = &tls.Config{Certificates: []tls.Certificate{server}}
	plain.StartTLS()
	defer plain.Close()
	if probeNAS(context.Background(), "10.0.0.9", dir, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, plain.Listener.Addr().String())
	}) == nil {
		t.Fatal("missing client authentication")
	}
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{{200, discovery, true}, {302, discovery, false}, {200, discovery + strings.Repeat(" ", 16384), false}, {403, discovery, false}} {
		var hits atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.RequestURI != "/ready" || r.Method != "GET" || r.Host != relayName+":15443" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || len(r.TLS.VerifiedChains) == 0 {
				t.Error("unexpected relay request")
			}
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			if tc.status == 302 {
				w.Header().Set("Location", "/elsewhere")
			}
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
		srv.StartTLS()
		defer srv.Close()
		dial := func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "10.0.0.9:15443" {
				t.Error("unexpected destination")
			}
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
		probe := func(ip string) bool { return probeNAS(context.Background(), ip, dir, dial) == nil }
		for _, ip := range []string{"", "127.0.0.1", "169.254.169.254", "8.8.8.8", "::1", "host.invalid"} {
			if probe(ip) {
				t.Fatal("invalid endpoint")
			}
		}
		if probe("10.0.0.9") != tc.ok || hits.Load() != 1 {
			t.Fatal("response or request count")
		}
		write("server-ca.pem", client)
		if probe("10.0.0.9") {
			t.Fatal("untrusted server")
		}
		write("server-ca.pem", root)
		_, rogue, otherKey := relayFixture(t, "other.invalid")
		write("client.pem", rogue)
		write("client.key", otherKey)
		if probe("10.0.0.9") || hits.Load() != 1 {
			t.Fatal("untrusted client")
		}
		write("client.pem", client)
		write("client.key", key)
	}
}
