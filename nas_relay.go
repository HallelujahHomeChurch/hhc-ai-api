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
	"time"
)

const relayName = "nas-relay.internal"

func checkNASRelay() error {
	const dir = "/run/secrets/nas-relay"
	return probeNAS(context.Background(), os.Getenv("NAS_RELAY_IP"), dir, (&net.Dialer{Timeout: 3 * time.Second}).DialContext)
}

// Each connection must complete the private TLS handshake and receive a
// CertificateRequest before net/http gets a socket for any request bytes.
// Identity directories are selected separately by each caller.
func nasRelayTransport(name, ip, dir string, dial func(context.Context, string, string) (net.Conn, error)) (*http.Transport, error) {
	port, clientCN, minTLS := "15443", "", uint16(tls.VersionTLS12)
	handshakeTimeout := 5 * time.Second
	switch name {
	case relayName:
	case nasFilesName:
		port, clientCN = "15444", "hhc-nas-files"
	case printHost:
		port, clientCN = "15446", "hhc-print"
	case nasRWRelayName:
		port, clientCN, minTLS = "15445", "hhc-nas-rw", tls.VersionTLS13
		// The isolated writer starts a new process for each accepted socket.
		handshakeTimeout = 15 * time.Second
	default:
		return nil, ErrUnavailable
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return nil, ErrUnavailable
	}
	root, err := os.ReadFile(filepath.Join(dir, "server-ca.pem"))
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(root) {
		return nil, ErrUnavailable
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.pem"), filepath.Join(dir, "client.key"))
	if err != nil || (clientCN != "" && (cert.Leaf == nil || cert.Leaf.Subject.CommonName != clientCN)) {
		return nil, ErrUnavailable
	}

	return &http.Transport{
		DialTLSContext: func(ctx context.Context, network, dest string) (net.Conn, error) {
			if network != "tcp" || dest != name+":"+port {
				return nil, ErrUnavailable
			}
			ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
			defer cancel()
			conn, err := dial(ctx, "tcp", net.JoinHostPort(addr.String(), port))
			if err != nil {
				return nil, ErrUnavailable
			}
			requested := false
			secure := tls.Client(conn, &tls.Config{
				MinVersion: minTLS, ServerName: name, RootCAs: pool,
				GetClientCertificate: func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
					if info.SupportsCertificate(&cert) != nil {
						return nil, ErrUnavailable
					}
					requested = true
					return &cert, nil
				},
			})
			if secure.HandshakeContext(ctx) != nil || !requested {
				conn.Close()
				return nil, ErrUnavailable
			}
			return secure, nil
		},
		DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192,
	}, nil
}

// No browser input, ambient proxy, public trust store or DSM session.
func probeNAS(ctx context.Context, ip, dir string, dial func(context.Context, string, string) (net.Conn, error)) error {
	tr, err := nasRelayTransport(relayName, ip, dir, dial)
	if err != nil {
		return err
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
	if err != nil || mt != "application/json" || res.StatusCode != http.StatusOK {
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
