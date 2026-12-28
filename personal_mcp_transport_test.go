package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPersonalMCPPublicDestination(t *testing.T) {
	for _, raw := range []string{"https://api.example.com/mcp", "https://api.example.com:443/mcp", "https://api.example.com/.well-known/oauth-protected-resource/mcp"} {
		if !publicMCPURL(raw) {
			t.Errorf("public URL rejected: %s", raw)
		}
	}
	for _, raw := range []string{"http://api.example.com/mcp", "https://user:pass@api.example.com/mcp", "https://api.example.com:8443/mcp", "https://api.example.com/mcp?query=1", "https://api.example.com/mcp#x", "https://api.example.com:/mcp", "https://localhost/mcp", "https://127.0.0.1/mcp", "https://[::1]/mcp", "https://x.ts.net/mcp", "https://mgmt.alive.org.tw/mcp", "https://management.azure.com/mcp", "https://ai.internal.region.azurecontainerapps.io/mcp", "https://api.example.com/%0d"} {
		if publicMCPURL(raw) {
			t.Errorf("unsafe URL accepted: %s", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !personalPublicIP(netip.MustParseAddr(raw)) {
			t.Errorf("public IP rejected: %s", raw)
		}
	}
	for _, raw := range []string{"0.0.0.0", "10.1.2.3", "100.100.100.200", "127.0.0.1", "168.63.129.16", "169.254.169.254", "172.16.0.1", "192.0.0.1", "192.0.2.1", "192.168.0.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.1.1.1", "240.0.0.1", "::", "::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "64:ff9b::a00:1", "fc00::1", "fe80::1", "ff02::1", "2001:db8::1", "2002:7f00:1::1", "3fff::1"} {
		if personalPublicIP(netip.MustParseAddr(raw)) {
			t.Errorf("unsafe IP accepted: %s", raw)
		}
	}
}

func TestPersonalMCPHTTPGuards(t *testing.T) {
	var requests atomic.Int32
	base := localIAM(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://other.example.com/mcp"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	client := newPersonalHTTPClient()
	client.Transport = personalPublicHTTP{base}
	for _, target := range []string{"https://127.0.0.1/mcp", "https://management.azure.com/mcp", "https://api.example.com/mcp?access_token=secret"} {
		if res, err := client.Get(target); err == nil {
			res.Body.Close()
			t.Fatal("unsafe target reached transport")
		}
	}
	req, _ := http.NewRequest("GET", "https://api.example.com/mcp", nil)
	req.Host = "127.0.0.1"
	if res, err := client.Do(req); err == nil {
		res.Body.Close()
		t.Fatal("Host override not rejected")
	}
	if requests.Load() != 0 {
		t.Fatal("rejected URLs made requests")
	}
	res, err := client.Get("https://api.example.com/mcp")
	if err != nil || res.StatusCode != 302 || requests.Load() != 1 {
		t.Fatal("redirect was followed")
	}
	res.Body.Close()
	// SSE must enforce the same duplicate-key rule as buffered JSON-RPC.
	for _, input := range []string{"data: {\"result\":1,\"result\":2}\n\n", "data: {bad json}\n\n"} {
		raw := strings.NewReader(input)
		body := &personalSSEBody{source: io.NopCloser(raw), reader: bufio.NewReader(raw)}
		if _, err := io.ReadAll(body); err == nil {
			t.Fatal("malformed event accepted")
		}
	}
	input := "id: 1\ndata: {\"result\":\ndata: 1}\n\n"
	raw := strings.NewReader(input)
	body := &personalSSEBody{source: io.NopCloser(raw), reader: bufio.NewReader(raw)}
	got, err := io.ReadAll(body)
	if err != nil || string(got) != input {
		t.Fatalf("valid multipart event failed: %v", err)
	}
}

func TestPersonalMCPSchema(t *testing.T) {
	tool := personalTool{Schema: json.RawMessage(`{"type":"object","required":["limit","q"],"additionalProperties":false,"properties":{"q":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":10}}}`)}
	if !validatePersonalArgs(tool, json.RawMessage(`{"q":"abc","limit":3}`)) {
		t.Fatal("valid arguments rejected")
	}
	for _, args := range []string{`{}`, `{"q":"abc","limit":0}`, `{"q":"abc","limit":3.2}`, `{"q":"abc","limit":3.00000000000000001}`, `{"q":"abc","limit":3,"extra":true}`, `{"q":"abc","q":"different","limit":3}`, `[]`, `null`, `{"q":"abc","limit":3} {}`} {
		if validatePersonalArgs(tool, json.RawMessage(args)) {
			t.Errorf("invalid arguments accepted: %s", args)
		}
	}
	tool.Schema = json.RawMessage(`{"type":"object","properties":{"q":{"$ref":"#/$defs/Q"}},"$defs":{"Q":{"type":"string","minLength":1}}}`)
	if !validatePersonalArgs(tool, json.RawMessage(`{"q":"ok"}`)) || validatePersonalArgs(tool, json.RawMessage(`{"q":5}`)) {
		t.Fatal("local ref validation")
	}
	for _, raw := range []string{`{"type":"object","properties":{"q":{"$ref":"https://external.example.com/schema"}}}`, `{"type":"object","properties":{"q":{"$ref":"#/$defs/Q"}},"$defs":{"Q":{"$ref":"#/$defs/Q"}}}`, `{"type":"object","properties":{"q":{"unknownConstraint":true}}}`, `{"type":"object","type":"object"}`, `{"type":"array"}`, `{"type":"object","$schema":"https://other.example.com/schema"}`} {
		if personalSchema(json.RawMessage(raw)) != nil {
			t.Errorf("unsafe schema accepted: %s", raw)
		}
	}
}

func TestPersonalMCPToolTransport(t *testing.T) {
	const endpointURL = "https://remote.example.com/mcp"
	secret := strings.Repeat("secret-token-", 4)
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	schema := map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}, "required": []string{"q"}}
	var calls atomic.Int32
	var echo atomic.Bool
	register := func(description string) {
		server.AddTool(&mcp.Tool{Name: "lookup", Description: description, InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			if string(req.Params.Arguments) != `{"q":"test"}` {
				t.Error("wrong arguments")
			}
			reply := "fixture result"
			if echo.Load() {
				reply = secret
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: reply}}}, nil
		})
	}
	register("fixture")
	server.AddTool(&mcp.Tool{Name: "write", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		t.Fatal("unexpected write")
		return nil, nil
	})
	endpoint := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{JSONResponse: true, Stateless: true}))
	defer endpoint.Close()
	target, _ := url.Parse(endpoint.URL)
	ep := personalEndpoint{URL: endpointURL, Auth: "bearer", Secret: secret}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	active := func() bool { return true }
	base := localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != endpointURL || r.Host != r.URL.Host || r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("Cookie") != "" || r.Header.Get("X-HHC-MCP-Actor") != "" || r.Header.Get("X-HHC-MCP-Role") != "" {
			t.Fatal("request escaped private transport boundary")
		}
		rr := r.Clone(r.Context())
		rr.URL.Host = target.Host
		rr.Host = target.Host
		return endpoint.Client().Transport.RoundTrip(rr)
	})
	transport := func() mcp.Transport {
		httpClient := &http.Client{Transport: personalMCPHTTP{base: base, ep: ep, operation: ctx, active: active}}
		return &mcp.StreamableClientTransport{Endpoint: endpointURL, HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1}
	}
	list, _, err := personalMCPRun(ctx, transport(), ep, active, nil, nil, "")
	if err != nil || len(list) != 2 || list[0].Name != "lookup" || !list[0].ReadOnly || list[1].ReadOnly || calls.Load() != 0 {
		t.Fatalf("discovery wrong, error %v: %v", err, list)
	}
	tool := list[0]
	for i := 0; i < 40; i++ {
		server.AddTool(&mcp.Tool{Name: fmt.Sprintf("aaa_%02d", i), InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			t.Fatal("unexpected large catalog execution")
			return nil, nil
		})
	}
	list, _, err = personalMCPRun(ctx, transport(), ep, active, nil, nil, "")
	if err != nil || len(list) != 32 {
		t.Fatal("bounded large catalog", err, len(list))
	}
	list, _, err = personalMCPRun(ctx, transport(), ep, active, nil, nil, "lookup")
	if err != nil || len(list) != 1 || list[0].Name != "lookup" {
		t.Fatal("filtered large catalog", err, len(list))
	}
	_, result, err := personalMCPRun(ctx, transport(), ep, active, &tool, json.RawMessage(`{"q":"test"}`), "")
	if err != nil || result != "fixture result" || calls.Load() != 1 {
		t.Fatalf("call failed: %v", err)
	}
	register("changed description")
	if _, _, err := personalMCPRun(ctx, transport(), ep, active, &tool, json.RawMessage(`{"q":"test"}`), ""); err == nil || calls.Load() != 1 {
		t.Fatal("changed tool reused confirmation")
	}
	register("fixture")
	echo.Store(true)
	if _, result, err := personalMCPRun(ctx, transport(), ep, active, &tool, json.RawMessage(`{"q":"test"}`), ""); err == nil || result != "" || calls.Load() != 2 {
		t.Fatal("secret echo wasn't rejected")
	}
}
