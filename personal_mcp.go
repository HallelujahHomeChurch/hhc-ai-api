package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/oauth2"
)

const personalMCPPath = "/hhc/personal-mcp"
const personalMCPCallback = personalMCPPath + "/callback"

type personalOAuthPending struct {
	id, revision, state, verifier string
	until                         time.Time
}

func (g *accessGate) hasPersonalMCP() bool {
	return g.mcp != nil && g.mcp.links != nil && g.desk != nil
}

func personalMCPBody(r *http.Request) (map[string]json.RawMessage, bool) {
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || len(r.Header.Values("Content-Encoding")) != 0 || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("Origin")) != 1 {
		return nil, false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 16385))
	defer clear(raw)
	var data map[string]json.RawMessage
	ok := personalDecode(raw, e, &data)
	return data, ok
}

func personalDecode(raw []byte, e error, data *map[string]json.RawMessage) bool {
	return e == nil && len(raw) <= 16384 && utf8.Valid(raw) && json.Unmarshal(raw, data) == nil && *data != nil && unique(json.NewDecoder(bytes.NewReader(raw)), 0)
}

func personalFields(d map[string]json.RawMessage, fields string) bool {
	keys := strings.Fields(fields)
	if len(d) != len(keys) {
		return false
	}
	for _, k := range keys {
		if d[k] == nil {
			return false
		}
	}
	return true
}

func personalText(t string, n int) bool {
	return len(t) <= n && utf8.ValidString(t) && strings.IndexFunc(t, unicode.IsControl) < 0 && !strings.ContainsAny(t, "\u2028\u2029")
}

func personalServerFrom(d map[string]json.RawMessage) (personalServer, bool) {
	if !personalFields(d, "action name url auth secret clientId clientSecret scope revision") {
		return personalServer{}, false
	}
	for _, k := range []string{"name", "url", "auth", "secret", "clientId", "clientSecret", "scope"} {
		var value string
		if string(d[k]) == "null" || json.Unmarshal(d[k], &value) != nil {
			return personalServer{}, false
		}
	}
	p := personalServer{ID: opaque(), Name: strings.TrimSpace(workerString(d, "name")), URL: workerString(d, "url"), Auth: workerString(d, "auth"), Secret: workerString(d, "secret"), ClientID: workerString(d, "clientId"), ClientSecret: workerString(d, "clientSecret"), Scope: strings.TrimSpace(workerString(d, "scope"))}
	if p.Name == "" || !personalText(p.Name, 100) || len(p.URL) > 512 || !publicMCPURL(p.URL) || !personalText(p.Secret, 4096) || !personalText(p.ClientID, 512) || !personalText(p.ClientSecret, 4096) || !personalText(p.Scope, 512) {
		return personalServer{}, false
	}
	if p.Auth == "oauth" {
		return p, p.Secret == "" && (p.ClientID != "" || p.ClientSecret == "")
	}
	if p.ClientID != "" || p.ClientSecret != "" || p.Scope != "" {
		return personalServer{}, false
	}
	return p, p.Auth == "none" && p.Secret == "" || (p.Auth == "bearer" || p.Auth == "api-key") && strings.TrimSpace(p.Secret) == p.Secret && p.Secret != ""
}

func (p personalConfigurations) render(w http.ResponseWriter) {
	type item struct {
		ID        string         `json:"id"`
		Name      string         `json:"name"`
		URL       string         `json:"url"`
		Auth      string         `json:"auth"`
		Connected bool           `json:"connected"`
		Tools     []personalTool `json:"tools"`
	}
	servers := []item{}
	for _, s := range p.Servers {
		tools := s.Tools
		if tools == nil {
			tools = []personalTool{}
		}
		servers = append(servers, item{s.ID, s.Name, s.URL, s.Auth, s.connected(), tools})
	}
	workerJSON(w, map[string]any{"revision": p.revision, "servers": servers})
}

func (g *accessGate) personalActive(ctx context.Context, r *http.Request, v accessSession) bool {
	if ctx.Err() != nil || v.links == nil || g.session(r, false) != v || !g.currentRole(ctx, v) {
		return false
	}
	u, role := g.profile(ctx, v.access)
	return u == v.user && role == v.role && g.session(r, false) == v && ctx.Err() == nil
}

func (g *accessGate) personalMCPPanel(w http.ResponseWriter, r *http.Request, v accessSession) {
	if !g.hasPersonalMCP() || v.links == nil {
		denyUI(w)
		return
	}
	d, ok := personalMCPBody(r)
	if !ok {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 85*time.Second)
	defer cancel()
	active := func() bool { return g.personalActive(ctx, r, v) }
	if !active() {
		denyUI(w)
		return
	}
	s := g.mcp.links
	key := s.personalKey(v.user)
	state, err := s.personalLoad(ctx, s.db, key, false)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if len(d) == 0 {
		state.render(w)
		return
	}
	if workerString(d, "revision") != state.revision {
		w.WriteHeader(409)
		return
	}
	current := func() bool {
		if !active() {
			return false
		}
		gen, exists, e := s.status(ctx, key)
		return e == nil && exists && gen == state.revision
	}
	save := func(p personalConfigurations) bool {
		if !active() {
			denyUI(w)
			return false
		}
		if !s.personalSave(ctx, key, p) {
			w.WriteHeader(409)
			return false
		}
		return true
	}
	render := func() {
		p, e := s.personalLoad(ctx, s.db, key, false)
		if e != nil {
			w.WriteHeader(503)
			return
		}
		if !active() {
			denyUI(w)
			return
		}
		p.render(w)
	}
	action := workerString(d, "action")
	if action == "oauth-info" {
		address := workerString(d, "url")
		if !personalFields(d, "action url revision") || !publicMCPURL(address) || len(address) > 512 {
			w.WriteHeader(400)
			return
		}
		select {
		case g.desk.slots <- struct{}{}:
			defer func() { <-g.desk.slots }()
		default:
			w.WriteHeader(429)
			return
		}
		cfg, e := personalOAuthInfo(ctx, address)
		if e != nil || !active() {
			w.WriteHeader(502)
			return
		}
		workerJSON(w, map[string]any{"issuer": cfg.Issuer, "tokenUrl": cfg.TokenURL, "redirectUri": personalOAuthRedirect(cfg), "scope": cfg.Scope, "registrationAvailable": cfg.RegistrationURL != ""})
		return
	}
	if action == "add" {
		p, valid := personalServerFrom(d)
		if !valid || len(state.Servers) >= personalLimit {
			w.WriteHeader(400)
			return
		}
		state.Servers = append(state.Servers, p)
		if save(state) {
			render()
		}
		return
	}
	server := state.find(workerString(d, "id"))
	if server == nil {
		w.WriteHeader(409)
		return
	}
	if action == "remove" {
		if !personalFields(d, "action id revision") {
			w.WriteHeader(400)
			return
		}
		list := make([]personalServer, 0, len(state.Servers)-1)
		for _, p := range state.Servers {
			if p.ID != server.ID {
				list = append(list, p)
			}
		}
		state.Servers = list
		if save(state) {
			render()
		}
		return
	}
	// A single bounded network operation shares the existing WebUI concurrency
	// limiter. Nothing runs in the background or on behalf of another owner.
	select {
	case g.desk.slots <- struct{}{}:
		defer func() { <-g.desk.slots }()
	default:
		w.WriteHeader(429)
		return
	}
	switch action {
	case "connect":
		if !personalFields(d, "action id revision") || server.Auth != "oauth" || server.connected() {
			w.WriteHeader(400)
			return
		}
		cfg := server.OAuth
		if cfg == nil {
			c, e := preparePersonalOAuth(ctx, server.URL, server.ClientID, server.ClientSecret, server.Scope)
			if e != nil || !current() {
				w.WriteHeader(502)
				return
			}
			cfg = &c
			server.OAuth = cfg
			// The discovered configuration contains the client credentials.
			server.ClientID, server.ClientSecret, server.Scope = "", "", ""
			if !save(state) {
				return
			}
			state, err = s.personalLoad(ctx, s.db, key, false)
			if err != nil {
				w.WriteHeader(503)
				return
			}
			server = state.find(server.ID)
			if server == nil || server.OAuth == nil || *server.OAuth != *cfg || server.connected() {
				w.WriteHeader(409)
				return
			}
		}
		p := &personalOAuthPending{id: server.ID, revision: state.revision, state: opaque(), verifier: oauth2.GenerateVerifier(), until: time.Now().Add(5 * time.Minute)}
		address, e := personalOAuthURL(*cfg, server.URL, p.state, p.verifier)
		if e != nil || !current() {
			w.WriteHeader(409)
			return
		}
		v.links.mu.Lock()
		v.links.personal = p
		v.links.mu.Unlock()
		workerJSON(w, map[string]string{"authorize": address, "issuer": cfg.Issuer, "scope": cfg.Scope, "tokenUrl": cfg.TokenURL, "redirectUri": personalOAuthRedirect(*cfg)})
	case "discover":
		filter := strings.TrimSpace(workerString(d, "filter"))
		if !(personalFields(d, "action id revision") || personalFields(d, "action id revision filter") && filter != "" && personalText(filter, 128)) {
			w.WriteHeader(400)
			return
		}
		ep, e := s.personalCredential(ctx, key, state.revision, server.ID, active)
		if e != nil || !current() {
			w.WriteHeader(409)
			return
		}
		tools, e := discoverPersonalMCP(ctx, ep, current, filter)
		if e != nil || !current() {
			w.WriteHeader(502)
			return
		}
		// Re-read to keep any rotated refresh token, then use exact CAS.
		fresh, e := s.personalLoad(ctx, s.db, key, false)
		if e != nil || fresh.revision != state.revision || fresh.find(server.ID) == nil {
			w.WriteHeader(409)
			return
		}
		fresh.find(server.ID).Tools = tools
		if save(fresh) {
			render()
		}
	case "preview", "confirm":
		fields := "action id revision tool arguments"
		if action == "confirm" {
			fields += " ticket"
		}
		if !personalFields(d, fields) || !server.connected() {
			w.WriteHeader(400)
			return
		}
		tool, found := server.tool(workerString(d, "tool"))
		args := d["arguments"]
		if !found || len(args) > 8192 || !validatePersonalArgs(tool, args) {
			w.WriteHeader(422)
			return
		}
		// Canonicalize ordering and whitespace, preserving number precision.
		var object map[string]json.RawMessage
		if json.Unmarshal(args, &object) != nil || object == nil {
			w.WriteHeader(422)
			return
		}
		args, _ = json.Marshal(object)
		owner := agentHash("personal-mcp", v.user, tabID(r), v.role)
		digest := agentHash(state.revision, server.ID, server.URL, tool, args)
		if action == "preview" {
			if !current() {
				w.WriteHeader(409)
				return
			}
			ticket := opaque()
			if _, ok := g.mcp.approvals.exchange(owner, "", agentProposal{digest: digest, ticket: sha256.Sum256([]byte(ticket)), expires: time.Now().Add(2 * time.Minute)}); !ok {
				w.WriteHeader(429)
				return
			}
			workerJSON(w, map[string]any{"label": server.Name, "url": server.URL, "tool": tool.Name, "args": args, "ticket": ticket, "readOnly": tool.ReadOnly})
			return
		}
		ticket := workerString(d, "ticket")
		if ticket == "" {
			w.WriteHeader(400)
			return
		}
		prior, ok := g.mcp.approvals.exchange(owner, ticket, agentProposal{})
		valid := func() bool { return time.Now().Before(prior.expires) && current() }
		if !ok || digest != prior.digest || !valid() {
			w.WriteHeader(409)
			return
		}
		ep, e := s.personalCredential(ctx, key, state.revision, server.ID, active)
		if e != nil || !valid() {
			w.WriteHeader(409)
			return
		}
		result, e := callPersonalMCP(ctx, ep, tool, args, valid)
		if e != nil || !valid() {
			w.WriteHeader(502)
			return
		}
		workerJSON(w, map[string]any{"result": result, "received": time.Now().UTC()})
	default:
		w.WriteHeader(400)
	}
}

func (g *accessGate) personalMCPAuthorization(w http.ResponseWriter, r *http.Request, v accessSession) {
	if !g.hasPersonalMCP() || v.links == nil {
		denyUI(w)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil || len(r.URL.RawQuery) > 8192 || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("code") == "" || q.Has("error") || len(q["iss"]) > 1 {
		denyUI(w)
		return
	}
	l := v.links
	l.mu.Lock()
	p := l.personal
	if p == nil || p.state != q.Get("state") || time.Now().After(p.until) {
		l.mu.Unlock()
		denyUI(w)
		return
	}
	l.personal = nil
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	active := func() bool { return time.Now().Before(p.until) && g.personalActive(ctx, r, v) }
	s := g.mcp.links
	key := s.personalKey(v.user)
	state, e := s.personalLoad(ctx, s.db, key, false)
	if e != nil || state.revision != p.revision || !active() {
		denyUI(w)
		return
	}
	server := state.find(p.id)
	if server == nil || server.OAuth == nil || server.Auth != "oauth" || server.connected() ||
		uiOrigin+r.URL.Path != personalOAuthRedirect(*server.OAuth) ||
		(server.OAuth.IssuerResponse || q.Has("iss")) && q.Get("iss") != server.OAuth.Issuer {
		denyUI(w)
		return
	}
	token, e := exchangePersonalOAuth(ctx, *server.OAuth, server.URL, q.Get("code"), p.verifier)
	if e != nil || token == nil || !active() {
		denyUI(w)
		return
	}
	server.Token = token
	if !s.personalSave(ctx, key, state) {
		denyUI(w)
		return
	}
	http.Redirect(w, r, "/hhc/connections/done", http.StatusSeeOther)
}
