package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const relayName = "nas-relay.internal"

func checkNASRelay() error {
	const dir = "/run/secrets/nas-relay"
	return probeNAS(context.Background(), os.Getenv("NAS_RELAY_IP"), dir, (&net.Dialer{Timeout: 3 * time.Second}).DialContext)
}

// No browser input, ambient proxy, public trust store or DSM session.
func probeNAS(ctx context.Context, ip, dir string, dial func(context.Context, string, string) (net.Conn, error)) error {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return ErrUnavailable
	}
	root, err := os.ReadFile(filepath.Join(dir, "server-ca.pem"))
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(root) {
		return ErrUnavailable
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.pem"), filepath.Join(dir, "client.key"))
	if err != nil {
		return ErrUnavailable
	}
	var requested atomic.Bool
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, "tcp", net.JoinHostPort(addr.String(), "15443"))
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: relayName, RootCAs: pool, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			requested.Store(true)
			return &cert, nil
		}},
		DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192,
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+relayName+":15443/ready", nil)
	if err != nil {
		return ErrUnavailable
	}
	// One round trip only. A redirect must never carry this identity elsewhere.
	res, err := tr.RoundTrip(req)
	if err != nil {
		return ErrUnavailable
	}
	defer res.Body.Close()
	mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || !requested.Load() || mt != "application/json" || res.StatusCode != http.StatusOK {
		return ErrUnavailable
	}
	const limit = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit || !validDiscovery(string(raw)) {
		return ErrUnavailable
	}
	return nil
}

func validDiscovery(raw string) bool {
	var result map[string]json.RawMessage
	var data map[string]map[string]json.RawMessage
	if !unique(json.NewDecoder(strings.NewReader(raw)), 0) || json.Unmarshal([]byte(raw), &result) != nil || string(result["success"]) != "true" || json.Unmarshal(result["data"], &data) != nil {
		return false
	}
	for key, v := range map[string]int{"SYNO.API.Auth": 6, "SYNO.FileStation.List": 2, "SYNO.FileStation.Search": 2, "SYNO.FileStation.Download": 2} {
		a := data[key]
		var minV, maxV int
		if string(a["path"]) != `"entry.cgi"` || json.Unmarshal(a["minVersion"], &minV) != nil || json.Unmarshal(a["maxVersion"], &maxV) != nil || minV < 1 || minV > v || maxV < v {
			return false
		}
		if key != "SYNO.API.Auth" && string(a["requestFormat"]) != `"JSON"` {
			return false
		}
	}
	return true
}
