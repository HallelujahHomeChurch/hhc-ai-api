package projector

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Credential pairs are scoped to one trusted application. Read credentials
// cannot invoke or discover any control tool.
type Credentials struct{ Read, Control string }

var credentialPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

func (c Credentials) Valid() bool {
	return credentialPattern.MatchString(c.Read) && credentialPattern.MatchString(c.Control) && c.Read != c.Control
}

type Request struct {
	Args
	RequestID string `json:"request_id,omitempty"`
	Expected  string `json:"expected_state,omitempty"`
	Expires   string `json:"expires_at,omitempty"`
}

func Schema(tool string, remote bool) map[string]any {
	properties := map[string]any{"target": map[string]any{"type": "string", "enum": []string{"left", "center"}}}
	required := []string{"target"}
	if tool == Input {
		properties["input"] = map[string]any{"type": "string", "description": "目前設備回報的訊源代碼，例如 32 或 33"}
		required = append(required, "input")
	}
	if tool == Mute {
		properties["mute"] = map[string]any{"type": "string", "enum": []string{"on", "off"}, "description": "同時遮蔽／恢復影像與聲音"}
		required = append(required, "mute")
	}
	if remote && tool != Status {
		properties["request_id"] = map[string]any{"type": "string", "description": "由已授權的呼叫服務產生的唯一操作識別碼"}
		properties["expected_state"] = map[string]any{"type": "string", "maxLength": 256}
		properties["expires_at"] = map[string]any{"type": "string", "format": "date-time"}
		required = append(required, "request_id", "expected_state", "expires_at")
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func ToolNames(control bool) []string {
	if control {
		return []string{Status, PowerOn, PowerOff, Input, Mute}
	}
	return []string{Status}
}
func Title(tool string) string {
	return map[string]string{Status: "查詢教會投影機即時狀態", PowerOn: "開啟教會投影機", PowerOff: "關閉教會投影機", Input: "切換教會投影機訊源", Mute: "遮蔽或恢復教會投影機影音"}[tool]
}
func ValidRequestID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.Version() == 4 && u.String() == id
}

func ParseArgs(tool string, raw json.RawMessage, remote bool) (Request, bool) {
	var r Request
	// Reject duplicate and unknown keys; MCP inputs are flat string objects.
	if len(raw) == 0 || len(raw) > 4096 {
		return r, false
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	start, e := dec.Token()
	if e != nil || start != json.Delim('{') {
		return r, false
	}
	fields := map[string]string{}
	for dec.More() {
		key, e := dec.Token()
		k, ok := key.(string)
		if e != nil || !ok {
			return r, false
		}
		if _, ok := fields[k]; ok {
			return r, false
		}
		var v string
		if dec.Decode(&v) != nil || v == "" {
			return r, false
		}
		fields[k] = v
	}
	if end, e := dec.Token(); e != nil || end != json.Delim('}') {
		return r, false
	}
	if _, e := dec.Token(); e != io.EOF {
		return r, false
	}
	r.Target = fields["target"]
	r.Input = fields["input"]
	r.Mute = fields["mute"]
	r.RequestID = fields["request_id"]
	r.Expected = fields["expected_state"]
	r.Expires = fields["expires_at"]
	expected := 1
	if tool == Input || tool == Mute {
		expected++
	}
	if remote && tool != Status {
		expected += 3
		if !ValidRequestID(r.RequestID) || r.Expected == "" || len(r.Expected) > 256 || !validExpiration(r.Expires) {
			return r, false
		}
	} else if r.RequestID != "" || r.Expected != "" || r.Expires != "" {
		return r, false
	}
	return r, len(fields) == expected && ValidArgs(tool, r.Args)
}

func validExpiration(raw string) bool {
	expiry, err := time.Parse(time.RFC3339Nano, raw)
	now := time.Now()
	return err == nil && expiry.After(now) && expiry.Before(now.Add(30*time.Second))
}

type replayGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (g *replayGuard) start(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for k, expiry := range g.seen {
		if !expiry.After(now) {
			delete(g.seen, k)
		}
	}
	if len(g.seen) >= 2048 || g.seen[id].After(now) {
		return false
	}
	g.seen[id] = now.Add(10 * time.Minute)
	return true
}

// Handler only accepts dedicated caller credentials over the private TLS endpoint.
func Handler(c *Controller, callers []Credentials) (http.Handler, error) {
	if len(callers) != 2 {
		return nil, ErrArgs
	}
	seen := map[string]bool{}
	for _, p := range callers {
		if !p.Valid() || seen[p.Read] || seen[p.Control] {
			return nil, ErrArgs
		}
		seen[p.Read] = true
		seen[p.Control] = true
	}
	guard := &replayGuard{seen: map[string]time.Time{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Origin") != "" {
			http.NotFound(w, r)
			return
		}
		provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		allowed, control := false, false
		if len(r.Header.Values("Authorization")) == 1 && credentialPattern.MatchString(provided) && r.Header.Get("Authorization") == "Bearer "+provided {
			for _, p := range callers {
				read := subtle.ConstantTimeCompare([]byte(provided), []byte(p.Read)) == 1
				write := subtle.ConstantTimeCompare([]byte(provided), []byte(p.Control)) == 1
				allowed = allowed || read || write
				control = control || write
			}
		}
		if !allowed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		server := mcp.NewServer(&mcp.Implementation{Name: "hhc-projectors", Version: "1"}, nil)
		for _, tool := range ToolNames(control) {
			write := tool != Status
			server.AddTool(&mcp.Tool{Name: tool, Title: Title(tool), Description: Title(tool), InputSchema: Schema(tool, true), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: !write, DestructiveHint: &write}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if req.Params == nil {
					return &mcp.CallToolResult{IsError: true}, nil
				}
				args, ok := ParseArgs(tool, req.Params.Arguments, true)
				if !ok || write && !guard.start(args.RequestID) {
					return &mcp.CallToolResult{IsError: true}, nil
				}
				ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
				defer cancel()
				if write {
					expiry, _ := time.Parse(time.RFC3339Nano, args.Expires)
					bounded, stop := context.WithDeadline(ctx, expiry)
					defer stop()
					ctx = bounded
				}
				result, err := c.Run(ctx, tool, args.Args, args.Expected)
				raw, _ := json.Marshal(result)
				return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
			})
		}
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 8192, Logger: slog.New(slog.DiscardHandler)}).ServeHTTP(w, r)
	}), nil
}

type Client struct {
	endpoint    string
	credentials Credentials
	transport   http.RoundTripper
}

func NewClient(endpoint string, credentials Credentials, ca []byte) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "/mcp" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !credentials.Valid() {
		return nil, ErrArgs
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, ErrArgs
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}, DisableKeepAlives: true}
	return &Client{endpoint, credentials, transport}, nil
}

type clientTransport struct {
	base            http.RoundTripper
	endpoint, token string
}

func (t clientTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != t.endpoint {
		return nil, ErrDevice
	}
	request := req.Clone(req.Context())
	request.Header.Set("Authorization", "Bearer "+t.token)
	response, err := t.base.RoundTrip(request)
	if err == nil {
		response.Body = http.MaxBytesReader(nil, response.Body, 64<<10)
	}
	return response, err
}

func (c *Client) Call(ctx context.Context, tool string, args Args, expected string, expiry time.Time, active func() bool) (*mcp.CallToolResult, error) {
	if !ValidArgs(tool, args) || !active() {
		return nil, ErrArgs
	}
	write := tool != Status
	token := c.credentials.Read
	request := Request{Args: args}
	if write {
		token = c.credentials.Control
		request.RequestID = uuid.NewString()
		request.Expected = expected
		if expiry.After(time.Now().Add(20 * time.Second)) {
			expiry = time.Now().Add(20 * time.Second)
		}
		request.Expires = expiry.UTC().Format(time.RFC3339Nano)
		if !validExpiration(request.Expires) || expected == "" {
			return nil, ErrArgs
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client := &http.Client{Transport: clientTransport{c.transport, c.endpoint, token}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "hhc-projector-client", Version: "1"}, &mcp.ClientOptions{Logger: slog.New(slog.DiscardHandler)}).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: c.endpoint, HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: 64 << 10}, nil)
	if err != nil {
		return nil, ErrDevice
	}
	defer session.Close()
	if !active() || write && !time.Now().Before(expiry) {
		return nil, ErrArgs
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: request})
	if err != nil || result == nil || !active() {
		return nil, ErrDevice
	}
	if len(result.Content) != 1 {
		return nil, errors.New("invalid projector response")
	}
	if _, ok := result.Content[0].(*mcp.TextContent); !ok {
		return nil, ErrDevice
	}
	return result, nil
}
