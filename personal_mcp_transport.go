package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type personalEndpoint struct{ URL, Auth, Secret string }

type personalTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	ReadOnly    bool            `json:"readOnly"`
}

var publicHostname = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var publicTLD = regexp.MustCompile(`^(?:[a-z]{2,63}|xn--[a-z0-9-]+)$`)

func personalPublicHost(host string) bool {
	host = strings.ToLower(host)
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || !publicTLD.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, label := range labels {
		if !publicHostname.MatchString(label) {
			return false
		}
	}
	for _, suffix := range []string{"localhost", "local", "localdomain", "internal", "lan", "intranet", "corp", "home.arpa", "onion", "ts.net", "alive.org.tw", "management.azure.com", "management.core.windows.net", "management.usgovcloudapi.net", "management.chinacloudapi.cn", "management.microsoftazure.de", "management.azure.stack", "management.azure.net", "management.azure.us", "management.core.usgovcloudapi.net", "management.core.chinacloudapi.cn"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return false
		}
	}
	return !strings.Contains(host, ".internal.")
}

func publicMCPURL(raw string) bool {
	if len(raw) == 0 || len(raw) > 2048 || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\\#") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return false
	}
	host := u.Hostname()
	return personalPublicHost(host) && (u.Host == host || u.Host == host+":443")
}

var nonPublicPersonalIP = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), // Azure WireServer.
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var allocatedPersonalIPv6 = netip.MustParsePrefix("2000::/3")

func personalPublicIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (!ip.Is4() && !allocatedPersonalIPv6.Contains(ip)) {
		return false
	}
	for _, prefix := range nonPublicPersonalIP {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// Resolve and check every returned address, then connect to that exact address.
func personalDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" || !personalPublicHost(host) || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
	if err != nil || len(ips) == 0 || len(ips) > 32 {
		return nil, ErrUnavailable
	}
	for _, ip := range ips {
		if !personalPublicIP(ip) {
			return nil, ErrUnavailable
		}
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrUnavailable
}

const personalMaxResponse = 256 << 10

type personalPublicHTTP struct{ base http.RoundTripper }

func (t personalPublicHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if !publicMCPURL(r.URL.String()) || (r.Host != "" && r.Host != r.URL.Host) {
		return nil, ErrUnavailable
	}
	res, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, ErrUnavailable
	}
	if res.ContentLength > personalMaxResponse {
		res.Body.Close()
		return nil, ErrUnavailable
	}
	res.Body = http.MaxBytesReader(nil, res.Body, personalMaxResponse)
	return res, nil
}
func newPersonalHTTPClient() *http.Client {
	tr := &http.Transport{
		DialContext:            personalDialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
		DisableKeepAlives:      true,
		DisableCompression:     true,
	}
	return &http.Client{Transport: personalPublicHTTP{tr}, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (ep personalEndpoint) valid() bool {
	if !publicMCPURL(ep.URL) || len(ep.Secret) > 4096 || !utf8.ValidString(ep.Secret) || strings.IndexFunc(ep.Secret, unicode.IsControl) >= 0 {
		return false
	}
	switch ep.Auth {
	case "none":
		return ep.Secret == ""
	case "bearer", "api-key":
		return ep.Secret != "" && strings.TrimSpace(ep.Secret) == ep.Secret
	default:
		return false
	}
}

type personalMCPHTTP struct {
	base      http.RoundTripper
	ep        personalEndpoint
	active    func() bool
	operation context.Context
}

func (t personalMCPHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.operation.Err() != nil || !t.active() || r.URL.String() != t.ep.URL || (r.Method != "POST" && r.Method != "GET" && r.Method != "DELETE") {
		return nil, ErrUnavailable
	}
	req := r.Clone(r.Context())
	req.Host = req.URL.Host
	req.Header = make(http.Header)
	for _, name := range []string{"Accept", "Content-Type", "Mcp-Protocol-Version", "Mcp-Session-Id", "Last-Event-Id"} {
		value := r.Header.Get(name)
		if len(value) > 4096 {
			return nil, ErrUnavailable
		}
		if value != "" {
			req.Header.Set(name, value)
		}
	}
	switch t.ep.Auth {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+t.ep.Secret)
	case "api-key":
		req.Header.Set("X-API-Key", t.ep.Secret)
	}
	res, err := t.base.RoundTrip(req)
	if err != nil || res == nil {
		return nil, ErrUnavailable
	}
	// JSON-RPC duplicate keys must be rejected before the SDK normalizes them.
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json":
		raw, err := io.ReadAll(io.LimitReader(res.Body, personalMaxResponse+1))
		res.Body.Close()
		if err != nil || len(raw) > personalMaxResponse || (len(raw) != 0 && !personalWireJSON(raw)) {
			return nil, ErrUnavailable
		}
		res.Body = io.NopCloser(bytes.NewReader(raw))
	case "text/event-stream":
		res.Body = &personalSSEBody{source: res.Body, reader: bufio.NewReader(io.LimitReader(res.Body, personalMaxResponse+1))}
	}
	return res, nil
}

func personalWireJSON(raw []byte) bool {
	return utf8.Valid(raw) && json.Valid(raw) && unique(json.NewDecoder(bytes.NewReader(raw)), 0)
}

// Validate each JSON-RPC SSE event before releasing it to the SDK. A
// fragmented event is buffered only until its delimiter, never until EOF.
type personalSSEBody struct {
	source  io.ReadCloser
	reader  *bufio.Reader
	pending []byte
	done    error
}

func (b *personalSSEBody) Close() error { return b.source.Close() }
func (b *personalSSEBody) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if len(b.pending) == 0 && b.done == nil {
		var event, data bytes.Buffer
		for {
			line, err := b.reader.ReadBytes('\n')
			event.Write(line)
			if event.Len() > personalMaxResponse {
				b.done = ErrUnavailable
				return 0, b.done
			}
			field := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
			if bytes.HasPrefix(field, []byte("data:")) {
				value := bytes.TrimPrefix(bytes.TrimPrefix(field, []byte("data:")), []byte(" "))
				data.Write(value)
				data.WriteByte('\n')
			}
			if err != nil || len(field) == 0 {
				if err != nil && err != io.EOF || data.Len() != 0 && !personalWireJSON(data.Bytes()) {
					b.done = ErrUnavailable
					return 0, b.done
				}
				b.done = err
				b.pending = event.Bytes()
				break
			}
		}
	}
	if len(b.pending) == 0 {
		return 0, b.done
	}
	n := copy(dst, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

const personalMaxSchema = 4096
const personalMaxArguments = 8192
const personalMaxResult = 8192

// Bound the expansion of untrusted schemas before using the standard validator.
func personalSchema(raw json.RawMessage) *jsonschema.Resolved {
	if len(raw) > personalMaxSchema || !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil || root == nil || root["type"] != "object" {
		return nil
	}
	budget := 128
	if !personalSchemaTree(root, root, 0, &budget) {
		return nil
	}
	var schema jsonschema.Schema
	if json.Unmarshal(raw, &schema) != nil {
		return nil
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil
	}
	return resolved
}

func personalSchemaTree(root map[string]any, node any, depth int, budget *int) bool {
	*budget--
	if depth > 16 || *budget < 0 {
		return false
	}
	if _, ok := node.(bool); ok {
		return true
	}
	obj, ok := node.(map[string]any)
	if !ok {
		return false
	}
	for key, value := range obj {
		switch key {
		case "$ref":
			// Permit bounded references to definitions in the same schema only.
			ref, ok := value.(string)
			if !ok || (!strings.HasPrefix(ref, "#/$defs/") && !strings.HasPrefix(ref, "#/definitions/")) {
				return false
			}
			parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
			if len(parts) != 2 || strings.ContainsAny(parts[1], "%~#") {
				return false
			}
			defs, ok := root[parts[0]].(map[string]any)
			target, found := defs[parts[1]]
			if !ok || !found || !personalSchemaTree(root, target, depth+1, budget) {
				return false
			}
		case "$schema":
			if value != "http://json-schema.org/draft-07/schema#" && value != "https://json-schema.org/draft-07/schema#" && value != "https://json-schema.org/draft/2020-12/schema" {
				return false
			}
		case "$defs", "definitions", "properties", "patternProperties", "dependentSchemas":
			children, ok := value.(map[string]any)
			if !ok {
				return false
			}
			for _, child := range children {
				if !personalSchemaTree(root, child, depth+1, budget) {
					return false
				}
			}
		case "items":
			if children, ok := value.([]any); ok {
				for _, child := range children {
					if !personalSchemaTree(root, child, depth+1, budget) {
						return false
					}
				}
			} else if !personalSchemaTree(root, value, depth+1, budget) {
				return false
			}
		case "prefixItems", "allOf", "anyOf", "oneOf":
			children, ok := value.([]any)
			if !ok {
				return false
			}
			for _, child := range children {
				if !personalSchemaTree(root, child, depth+1, budget) {
					return false
				}
			}
		case "additionalProperties", "additionalItems", "propertyNames", "unevaluatedProperties", "unevaluatedItems", "contains", "not", "if", "then", "else", "contentSchema":
			if !personalSchemaTree(root, value, depth+1, budget) {
				return false
			}
		case "type", "enum", "const", "multipleOf", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minLength", "maxLength", "pattern",
			"minItems", "maxItems", "uniqueItems", "minContains", "maxContains", "minProperties", "maxProperties", "required", "dependentRequired", "format",
			"title", "description", "default", "deprecated", "readOnly", "writeOnly", "examples", "$comment", "contentEncoding", "contentMediaType":
			// Schema.Resolve validates the standard keyword values.
		default:
			return false
		}
	}
	return true
}

func validatePersonalArgs(tool personalTool, args json.RawMessage) bool {
	schema := personalSchema(tool.Schema)
	if schema == nil || len(args) > personalMaxArguments || !utf8.Valid(args) || !json.Valid(args) || !unique(json.NewDecoder(bytes.NewReader(args)), 0) {
		return false
	}
	var value map[string]any
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	if dec.Decode(&value) != nil || value == nil {
		return false
	}
	normalized, ok := personalJSONNumbers(value)
	return ok && schema.Validate(normalized) == nil
}

// The validator expects float64 JSON numbers. Reject values whose wire
// decimal would change when converted, rather than approving rounded inputs.
func personalJSONNumbers(value any) (any, bool) {
	switch v := value.(type) {
	case json.Number:
		raw := v.String()
		f, err := v.Float64()
		if err != nil || len(raw) > 64 || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		if i := strings.IndexAny(raw, "eE"); i >= 0 {
			exponent, err := strconv.Atoi(raw[i+1:])
			if err != nil || exponent < -400 || exponent > 400 {
				return nil, false
			}
		}
		original, ok := new(big.Rat).SetString(raw)
		canonical, exact := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
		return f, ok && exact && original.Cmp(canonical) == 0
	case map[string]any:
		for key, item := range v {
			normalized, ok := personalJSONNumbers(item)
			if !ok {
				return nil, false
			}
			v[key] = normalized
		}
	case []any:
		for i, item := range v {
			normalized, ok := personalJSONNumbers(item)
			if !ok {
				return nil, false
			}
			v[i] = normalized
		}
	}
	return value, true
}

func personalHasSecret(value any, secret string) bool {
	if secret == "" {
		return false
	}
	switch v := value.(type) {
	case string:
		return strings.Contains(v, secret)
	case map[string]any:
		for key, item := range v {
			if strings.Contains(key, secret) || personalHasSecret(item, secret) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if personalHasSecret(item, secret) {
				return true
			}
		}
	}
	return false
}

func personalToolList(ctx context.Context, session *mcp.ClientSession, secret, filter, exact string) ([]personalTool, error) {
	tools := []personalTool{}
	seen := map[string]bool{}
	var params mcp.ListToolsParams
	count, size := 0, 0
	for page := 0; page < 5; page++ {
		list, err := session.ListTools(ctx, &params)
		if err != nil || list == nil || len(list.Tools) > 128 || len(list.NextCursor) > 1024 {
			return nil, ErrUnavailable
		}
		for _, item := range list.Tools {
			count++
			if item == nil || seen[item.Name] || count > 256 {
				return nil, ErrUnavailable
			}
			seen[item.Name] = true
			if exact != "" && item.Name != exact || filter != "" && !strings.Contains(strings.ToLower(item.Name+" "+item.Description), strings.ToLower(filter)) {
				continue
			}
			raw, err := json.Marshal(item.InputSchema)
			if err != nil || !mcpName.MatchString(item.Name) || len(item.Description) > 1024 || !utf8.ValidString(item.Description) ||
				personalHasSecret(item.Name, secret) || personalHasSecret(item.Description, secret) || personalHasSecret(item.InputSchema, secret) || personalSchema(raw) == nil {
				continue
			}
			a := item.Annotations
			tool := personalTool{Name: item.Name, Description: item.Description, Schema: raw, ReadOnly: a != nil && a.ReadOnlyHint && (a.DestructiveHint == nil || !*a.DestructiveHint)}
			cost := len(raw) + len(tool.Name) + len(tool.Description)
			if len(tools) >= 32 || size+cost > 40<<10 {
				continue
			}
			size += cost
			tools = append(tools, tool)
		}
		if list.NextCursor == "" {
			sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
			return tools, nil
		}
		params.Cursor = list.NextCursor
	}
	return nil, ErrUnavailable
}

func personalMCPRun(ctx context.Context, transport mcp.Transport, ep personalEndpoint, active func() bool, selected *personalTool, args json.RawMessage, filter string) ([]personalTool, string, error) {
	if !active() {
		return nil, "", ErrUnavailable
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "Ezra", Version: "1"}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}, Logger: slog.New(slog.DiscardHandler)})
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, "", ErrUnavailable
	}
	defer session.Close()
	exact := ""
	if selected != nil {
		exact = selected.Name
	}
	list, err := personalToolList(ctx, session, ep.Secret, filter, exact)
	if err != nil || !active() || ctx.Err() != nil {
		return nil, "", ErrUnavailable
	}
	if selected == nil {
		return list, "", nil
	}
	if !validatePersonalArgs(*selected, args) {
		return nil, "", ErrUnavailable
	}
	match := false
	for _, tool := range list {
		if tool.Name == selected.Name && tool.Description == selected.Description && tool.ReadOnly == selected.ReadOnly && bytes.Equal(tool.Schema, selected.Schema) {
			match = true
			break
		}
	}
	if !match || !active() || ctx.Err() != nil {
		return nil, "", ErrUnavailable
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: selected.Name, Arguments: args})
	if err != nil || result == nil || result.IsError || len(result.InputRequests) != 0 || result.RequestState != "" || !active() || ctx.Err() != nil {
		return nil, "", ErrUnavailable
	}
	if result.StructuredContent != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil || len(raw) > personalMaxResult || personalHasSecret(result.StructuredContent, ep.Secret) || ep.Secret != "" && bytes.Contains(raw, []byte(ep.Secret)) {
			return nil, "", ErrUnavailable
		}
		return nil, string(raw), nil
	}
	var out strings.Builder
	for _, content := range result.Content {
		plain, ok := content.(*mcp.TextContent)
		if !ok || plain == nil || personalHasSecret(plain.Text, ep.Secret) || !utf8.ValidString(plain.Text) || out.Len()+len(plain.Text)+1 > personalMaxResult {
			return nil, "", ErrUnavailable
		}
		if out.Len() != 0 {
			out.WriteByte('\n')
		}
		out.WriteString(plain.Text)
	}
	if strings.TrimSpace(out.String()) == "" {
		return nil, "", ErrUnavailable
	}
	return nil, out.String(), nil
}
func personalMCPTransport(ctx context.Context, ep personalEndpoint, active func() bool) mcp.Transport {
	client := newPersonalHTTPClient()
	client.Transport = personalMCPHTTP{base: client.Transport, ep: ep, active: active, operation: ctx}
	return &mcp.StreamableClientTransport{Endpoint: ep.URL, HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: personalMaxResponse}
}

func discoverPersonalMCP(ctx context.Context, ep personalEndpoint, active func() bool, filter string) ([]personalTool, error) {
	if !ep.valid() {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	list, _, err := personalMCPRun(ctx, personalMCPTransport(ctx, ep, active), ep, active, nil, nil, filter)
	return list, err
}

func callPersonalMCP(ctx context.Context, ep personalEndpoint, tool personalTool, args json.RawMessage, active func() bool) (string, error) {
	if !ep.valid() || !validatePersonalArgs(tool, args) {
		return "", ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, result, err := personalMCPRun(ctx, personalMCPTransport(ctx, ep, active), ep, active, &tool, args, "")
	return result, err
}
