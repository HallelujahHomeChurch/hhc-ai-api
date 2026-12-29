package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise the real wire contract and SQLite through loopback. Neither the
// renderer nor the device transport is available to this fixture.
func TestPrintRelayContract(t *testing.T) {
	dir := t.TempDir()
	_, ca, key := relayFixture(t, printHost)
	_, client, secret := relayFixture(t, "hhc-print")
	block, _ := pem.Decode(client)
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"server-ca.pem": ca, "server.key": key, "client.pem": client, "client.key": secret} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	const program = `
import sys, ssl
sys.path.insert(0, sys.argv[1])
import relay
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.verify_mode = ssl.CERT_REQUIRED
tls.load_verify_locations("client.pem")
tls.load_cert_chain("server-ca.pem", "server.key")

with relay.Relay(("127.0.0.1",0),relay.Handler) as s:
    s.tls, s.peer, s.client_pin = tls, "127.0.0.1", sys.argv[2]
    s.profile, s.db = "a"*64, relay.open_db("receipts")
    s.prepare_job = lambda pdf: pdf
    s.send_job = lambda data, until: open("calls","ab").write(data)
    print(s.server_port, flush=True)
    s.serve_forever()
`
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	path, err := filepath.Abs("printing")
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3.13")
	if err != nil {
		python = "python3"
	}
	cmd := exec.CommandContext(ctx, python, "-IB", "-c", program, path, fmt.Sprintf("%x", sha256.Sum256(block.Bytes)))
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	port, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	tr, err := nasRelayTransport(printHost, "10.0.0.9", dir, func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "10.0.0.9:15446" {
			return nil, ErrUnavailable
		}
		return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+strings.TrimSpace(port))
	})
	if err != nil {
		t.Fatal(err)
	}
	fx := setupNativeOIDCMCP(t, &accessGate{desk: &desk{master: []byte("fixture")}})
	fx.g.nativeOIDC.delivery = &printDelivery{strings.Repeat("a", 64), tr}
	a := fx.principal(t, fx.alice, nativeFixtureAlice, true)
	b := fx.principal(t, fx.bob, nativeFixtureBob, true)
	id := uuid.NewString()
	pdf := []byte("%PDF-fixture")
	for range 2 {
		if got := b.printRequest(ctx, "submit", id, pdf, time.Now().Add(time.Minute)); got != "sent" {
			t.Fatal(got)
		}
	}
	if b.printRequest(ctx, "status", id, nil, time.Time{}) != "sent" || a.printRequest(ctx, "status", id, nil, time.Time{}) != "not_found" {
		t.Fatal("receipt ownership")
	}
	got, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(got) != string(pdf) {
		t.Fatal("expected one handoff")
	}
}

func TestPrintAmbiguousTimeout(t *testing.T) {
	fx := setupNativeOIDCMCP(t, &accessGate{desk: &desk{master: []byte("fixture")}})
	b := fx.principal(t, fx.bob, nativeFixtureBob, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count := 0
	id := uuid.NewString()
	fx.g.nativeOIDC.delivery = &printDelivery{strings.Repeat("a", 64), localIAM(func(r *http.Request) (*http.Response, error) {
		count++
		cancel()
		return nil, context.DeadlineExceeded
	})}
	if b.printRequest(ctx, "submit", id, []byte("%PDF-test"), time.Now().Add(-time.Second)) != "failed" || count != 0 {
		t.Fatal("expired request reached transport")
	}
	result, err := b.printReceipt(ctx, "submit", id, []byte("%PDF-test"), time.Now().Add(time.Minute))
	if err != nil || result.IsError || count != 1 {
		t.Fatal("lost outcome", err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, id) || !strings.Contains(text, "unknown") || !strings.Contains(text, "hhc_print_status") {
		t.Fatal("missing status lookup")
	}
}
