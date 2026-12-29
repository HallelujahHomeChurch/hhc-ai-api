package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const printHost = "print-relay.internal"

type printDelivery struct {
	profile   string
	transport http.RoundTripper
}

func printTransport(env func(string) string) (*printDelivery, error) {
	ip, profile := env("PRINT_RELAY_IP"), env("PRINT_C_PROFILE")
	if ip == "" && profile == "" {
		return nil, nil
	}
	if !ownerPrefix.MatchString(profile) || env("WEBUI_MCP_PRINT_PREVIEW") != "true" {
		return nil, ErrUnavailable
	}
	tr, err := nasRelayTransport(printHost, ip, "/run/secrets/print-relay", (&net.Dialer{Timeout: 3 * time.Second}).DialContext)
	if err != nil {
		return nil, err
	}
	return &printDelivery{profile, tr}, nil
}

// One HTTP attempt. The relay owns the durable record; a broken connection
// cannot distinguish a lost acknowledgement from a lost request.
func (p nativeMCPPrincipal) printRequest(ctx context.Context, action, id string, pdf []byte, expires time.Time) string {
	d := p.g.nativeOIDC.delivery
	if d == nil || (action != "status" && action != "submit") || !nasTab.MatchString(id) || !p.active(ctx) {
		return "unknown"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+printHost+":15446/v1/"+action, bytes.NewReader(pdf))
	if err != nil {
		return "unknown"
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/pdf")
	req.Header.Set("X-Job", id)
	req.Header.Set("X-Owner", fmt.Sprintf("%x", p.g.desk.key(p.session.user, "print-owner")))
	req.Header.Set("X-Profile", d.profile)
	if action == "submit" {
		if time.Now().Unix() >= expires.Unix() || ctx.Err() != nil {
			return "failed"
		}
		req.Header.Set("X-Until", strconv.FormatInt(expires.Unix(), 10))
		req.Header.Set("X-Proof", fmt.Sprintf("%x", sha256.Sum256(pdf)))
	}
	res, err := d.transport.RoundTrip(req)
	if err != nil {
		return "unknown"
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32))
	if err == nil && res.StatusCode == 200 && res.Header.Get("X-Job") == id {
		switch string(body) {
		case "sent", "failed", "unknown", "not_found":
			return string(body)
		}
	}
	return "unknown"
}

func (p nativeMCPPrincipal) printReceipt(ctx context.Context, action, id string, pdf []byte, expires time.Time) (*mcp.CallToolResult, error) {
	state := p.printRequest(ctx, action, id, pdf, expires)
	if !p.active(ctx) {
		if action != "submit" {
			return nativeMCPUnavailable()
		}
		// The caller already saw this opaque ID in the browser confirmation.
		// Never disclose status after revocation or imply a retry is safe.
		state = "unknown"
	}
	message := map[string]string{"sent": "已傳送，未確認出紙。請核對實體成品。", "failed": "交付前停止，未送出。", "unknown": "結果不明，只可使用 hhc_print_status 查詢此 job_id，禁止重送。", "not_found": "未找到本人收據，禁止據此重送。"}[state]
	return nativeBackendResult(map[string]string{"job_id": id, "state": state, "message": message})
}
