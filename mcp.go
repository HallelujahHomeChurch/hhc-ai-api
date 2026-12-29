package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The deployment owns the destination, scoped read credential, tool name,
// role and complete allowed argument sets. Neither text nor a Skill grants access.
const mcpDir = "/run/secrets/hhc-mcp/"
const mcpFile = mcpDir + "catalog.json"

type mcpBinding struct {
	OAuth                                         *personalOAuth
	Auth, Revision                                string
	ID, Label, Role, Skill, Endpoint, Token, Tool string
	Choices                                       []map[string]string
}
type mcpRegistry struct {
	nativeMode bool
	links      *linkStore
	read       func(string) ([]byte, error)
	transport  http.RoundTripper
	approvals  agentProposals
}

var mcpURL = regexp.MustCompile(`^https://[a-z0-9][a-z0-9.-]{1,220}\.[a-z]{2,24}/(?:[a-zA-Z0-9_-]+/)*mcp/?$`)
var mcpName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
var mcpAlias = regexp.MustCompile(`^[\pL\pN_-]{1,64}$`)

func loadMCP(nativeMode bool) (*mcpRegistry, error) {
	if _, err := os.Stat(mcpFile); os.IsNotExist(err) {
		return nil, nil
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DisableKeepAlives = true
	reg := &mcpRegistry{nativeMode: nativeMode, read: os.ReadFile, transport: tr}
	entries := reg.catalog()
	if entries == nil {
		return nil, ErrUnavailable
	}
	store, err := openLinks()
	if err != nil {
		return nil, ErrUnavailable
	}
	reg.links = store
	return reg, nil
}
func (reg *mcpRegistry) catalog() []mcpBinding {
	raw, err := reg.read(mcpFile)
	defer clear(raw)
	if err != nil || len(raw) > 65536 || !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return nil
	}
	var entries []mcpBinding
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&entries) != nil || len(entries) > 32 {
		return nil
	}
	seen := map[string]bool{}
	for _, b := range entries {
		if b.Revision != "" || seen[b.ID] || !skillSlug.MatchString(b.ID) || !mcpAlias.MatchString(b.Label) || !(reg.nativeMode && b.Skill == "" || sharedID.MatchString(b.Skill)) ||
			!mcpName.MatchString(b.Tool) ||
			(b.Role != "admin" && b.Role != "user") {
			return nil
		}
		if b.OAuth != nil {
			file := map[string]string{"drive": "google-client-secret", "onedrive": "onedrive-client-secret", "canva": "canva-client-secret"}[b.OAuth.Provider]
			if file == "" || b.Auth != "" {
				return nil
			}
			secret, err := reg.read(mcpDir + file)
			b.OAuth.ClientSecret = string(secret)
			clear(secret)
			if err != nil || !b.personalValid() {
				return nil
			}
		} else if (b.Auth != "" && b.Auth != "bearer" && b.Auth != "api-key") || !mcpURL.MatchString(b.Endpoint) || !validToken.MatchString(b.Token) || len(b.Choices) == 0 || len(b.Choices) > 64 {
			return nil
		}
		for _, args := range b.Choices {
			if args == nil || len(args) > 8 {
				return nil
			}
			for k, v := range args {
				if !mcpName.MatchString(k) || !mcpAlias.MatchString(v) {
					return nil
				}
			}
		}
		seen[b.ID] = true
	}
	return entries
}

type mcpHTTP struct {
	base                   http.RoundTripper
	binding                mcpBinding
	actor, role, requestID string
}

func (t mcpHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != t.binding.Endpoint {
		return nil, ErrUnavailable
	}
	req := r.Clone(r.Context())
	if t.binding.Auth == "api-key" {
		req.Header.Set("X-API-Key", t.binding.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+t.binding.Token)
	}
	req.Header.Set("X-HHC-MCP-Actor", t.actor)
	req.Header.Set("X-HHC-MCP-Role", t.role)
	req.Header.Set("X-HHC-MCP-Request", t.requestID)
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	res.Body = http.MaxBytesReader(nil, res.Body, 256<<10)
	return res, nil
}
func readMCP(ctx context.Context, transport *http.Client, endpoint, name string, args any, pages int, active func() bool) (*mcp.CallToolResult, bool) {
	return callReadTool(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: 256 << 10, HTTPClient: transport}, name, args, pages, active)
}
func callReadTool(ctx context.Context, transport mcp.Transport, name string, args any, pages int, active func() bool) (*mcp.CallToolResult, bool) {
	client := mcp.NewClient(&mcp.Implementation{Name: "hhc-chat", Version: "1"}, &mcp.ClientOptions{Logger: slog.New(slog.DiscardHandler)})
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, false
	}
	defer session.Close()
	found := false
	var params mcp.ListToolsParams
	for page := 0; page < pages; page++ {
		list, err := session.ListTools(ctx, &params)
		if err != nil || len(list.Tools) > 128 {
			return nil, false
		}
		for _, tool := range list.Tools {
			if tool == nil {
				return nil, false
			}
			if tool.Name != name {
				continue
			}
			a := tool.Annotations
			if found || a == nil || !a.ReadOnlyHint || a.DestructiveHint != nil && *a.DestructiveHint {
				return nil, false
			}
			found = true
		}
		params.Cursor = list.NextCursor
		if params.Cursor == "" {
			break
		}
	}
	if !found || params.Cursor != "" || !active() {
		return nil, false
	}
	// nil is reserved for registration checks. Catalog choices cannot be nil.
	if args == nil {
		return nil, true
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || result == nil || result.IsError || !active() {
		return nil, false
	}
	return result, true
}

func (t mcpHTTP) read(ctx context.Context, args any, active func() bool) (*mcp.CallToolResult, bool) {
	client := &http.Client{Transport: t, Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return readMCP(ctx, client, t.binding.Endpoint, t.binding.Tool, args, 1, active)
}
func (t mcpHTTP) query(ctx context.Context, index int, active func() bool) (string, bool) {
	result, ok := t.read(ctx, t.binding.Choices[index], active)
	if !ok || len(result.Content) != 1 {
		return "", false
	}
	plain, ok := result.Content[0].(*mcp.TextContent)
	if !ok || strings.TrimSpace(plain.Text) == "" || len(plain.Text) > 8192 || strings.Contains(plain.Text, t.binding.Token) {
		return "", false
	}
	return plain.Text, true
}

func (g *accessGate) mcpSkill(ctx context.Context, v accessSession, b mcpBinding) (policyRecord, bool) {
	req, _ := http.NewRequestWithContext(ctx, "GET", webuiLocal+skillsPath+"/id/"+b.Skill, nil)
	req.Header.Set("Authorization", "Bearer "+v.localToken)
	req.Header.Set(trustedUser, v.user)
	req.Header.Set(trustedRole, "user")
	var skill policyRecord
	ok := g.read(req, &skill) && skill.ID == b.Skill && strings.HasPrefix(skill.Name, "共用 · ") && skill.Active != nil && *skill.Active && skill.Version != "" && len(skill.Text) > 0 && len(skill.Text) <= 32000
	return skill, ok
}

func (g *accessGate) mcpPanel(w http.ResponseWriter, r *http.Request, v accessSession) {
	if g.mcp == nil || g.desk == nil || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Origin")) != 1 || len(r.Header.Values("Authorization")) != 0 {
		denyUI(w)
		return
	}
	d, ok := workerBody(r)
	if !ok {
		w.WriteHeader(400)
		return
	}
	if r.URL.Path == "/hhc/mcp/admin" {
		g.manageMCP(w, r, v, d)
		return
	}
	s := g.mcp.selection(r.Context())
	if s == nil {
		w.WriteHeader(503)
		return
	}
	id := workerString(d, "id")
	forget := len(d) == 2 && workerString(d, "connection") == "forget"
	var b mcpBinding
	menu := []map[string]string{}
	for _, item := range s.profiles {
		if len(d) != 0 && item.ID != id {
			continue
		}
		role, enabled := s.roles[fingerprint(item)]
		allowed := enabled && (role == v.role || v.role == "admin")
		row := map[string]string{"id": item.ID, "label": item.Label}
		if item.OAuth != nil {
			if v.links == nil {
				continue
			}
			row["provider"] = item.OAuth.Provider
			// Disabling a tool must not trap the owner's existing personal grant.
			if len(d) == 0 || forget {
				key := g.mcp.links.owner(v.user, item, item.OAuth.provider())
				_, linked, err := g.mcp.links.status(r.Context(), key)
				if err != nil {
					w.WriteHeader(503)
					return
				}
				if !linked && !allowed {
					continue
				}
				if forget {
					if _, err = g.mcp.links.reset(r.Context(), key, false); err != nil {
						w.WriteHeader(503)
						return
					}
					v.links.mu.Lock()
					delete(v.links.byID, item.ID)
					v.links.mu.Unlock()
					workerJSON(w, struct{}{})
					return
				}
				if linked {
					row["linked"] = "true"
				}
				if !allowed {
					row["forgetOnly"] = "true"
				}
			}
		}
		if !allowed && row["forgetOnly"] == "" {
			continue
		}
		menu = append(menu, row)
		if item.ID == id && allowed {
			b = item
			b.Role, b.Revision = role, s.revision
		}
	}
	if len(d) == 0 {
		workerJSON(w, menu)
		return
	}
	if b.ID == "" || forget {
		w.WriteHeader(409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 85*time.Second)
	defer cancel()
	select {
	case g.desk.slots <- struct{}{}:
		defer func() { <-g.desk.slots }()
	default:
		w.WriteHeader(429)
		return
	}
	skill, ok := g.mcpSkill(ctx, v, b)
	if !ok {
		w.WriteHeader(409)
		return
	}
	active := func() bool {
		if ctx.Err() != nil || g.session(r, false) != v || !g.currentRole(ctx, v) {
			return false
		}
		user, role := g.profile(ctx, v.access)
		if user != v.user || role != v.role {
			return false
		}
		current, ok := g.mcpSkill(ctx, v, b)
		return ok && current.Version == skill.Version && current.Text == skill.Text && g.mcp.current(ctx, b) && g.session(r, false) == v && ctx.Err() == nil
	}
	owner := agentHash("mcp", v.user, tabID(r), v.role)
	if b.OAuth != nil {
		g.personalPanel(ctx, w, v, b, d, owner, skill, active)
		return
	}
	ticket := workerString(d, "ticket")
	if ticket == "" {
		question := strings.TrimSpace(workerString(d, "question"))
		if len(d) != 2 || question == "" || len(question) > 720 || strings.ContainsRune(question, 0) {
			w.WriteHeader(400)
			return
		}
		policy, e := g.globalText(ctx)
		if e != nil || !active() {
			w.WriteHeader(409)
			return
		}
		in, _ := json.Marshal(map[string]any{"question": question, "choices": b.Choices})
		payload := map[string]any{"model": alias, "messages": []turn{{"system", policy + "\n" + skill.Text + "\n只為本次唯讀查詢選出一個符合需求的 choices 索引。只輸出從 0 開始的十進位整數。不確定或有歧義就輸出 -1。"}, {"user", string(in)}}}
		var res struct{ Choices []struct{ Message turn } }
		err := g.desk.post(context.WithValue(ctx, usageUserKey{}, v.user), g.desk.ai+uiBase+"/chat/completions", payload, &res)
		if err != nil || len(res.Choices) != 1 || res.Choices[0].Message.Role != "assistant" {
			w.WriteHeader(502)
			return
		}
		choice := strings.TrimSpace(res.Choices[0].Message.Content)
		index, err := strconv.Atoi(choice)
		if err != nil || index < 0 || index >= len(b.Choices) || strconv.Itoa(index) != choice || !active() {
			w.WriteHeader(422)
			return
		}
		ticket = opaque()
		proposal := agentProposal{ticket: sha256.Sum256([]byte(ticket)), digest: agentHash(b, skill.Version, skill.Text, choice), expires: time.Now().Add(2 * time.Minute)}
		if _, ok := g.mcp.approvals.exchange(owner, "", proposal); !ok {
			w.WriteHeader(429)
			return
		}
		workerJSON(w, map[string]any{"ticket": ticket, "choice": choice, "label": b.Label, "tool": b.Tool, "args": b.Choices[index]})
		return
	}
	choice := workerString(d, "choice")
	index, err := strconv.Atoi(choice)
	prior, ok := g.mcp.approvals.exchange(owner, ticket, agentProposal{})
	if !ok || len(d) != 3 || err != nil || index < 0 || index >= len(b.Choices) || prior.digest != agentHash(b, skill.Version, skill.Text, choice) || !active() {
		w.WriteHeader(409)
		return
	}
	call := mcpHTTP{g.mcp.transport, b, hex.EncodeToString(g.desk.key(v.user, "mcp:"+b.ID)), v.role, opaque()}
	text, ok := call.query(ctx, index, func() bool { return active() && time.Now().Before(prior.expires) })
	if !ok || !active() {
		w.WriteHeader(502)
		return
	}
	workerJSON(w, map[string]any{"result": text, "received": time.Now().UTC()})
}
