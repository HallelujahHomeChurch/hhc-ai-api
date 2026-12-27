package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

type personalOAuth struct{ Provider, ClientID, ClientSecret string }

var googleClient = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,192}\.apps\.googleusercontent\.com$`)

func (b mcpBinding) personalValid() bool {
	p := b.OAuth
	return p != nil && p.Provider == "drive" && googleClient.MatchString(p.ClientID) && validToken.MatchString(p.ClientSecret) &&
		b.Tool == driveSearch.tool && b.Endpoint == "" && b.Token == "" && b.Choices == nil
}

type personalGrant struct {
	generation      string
	digest          [32]byte
	state, verifier string
	until           time.Time
	token           *oauth2.Token
}

// Each fresh HHC sign-in owns a separate store. Silent renewal preserves it
// only after the Account and local WebUI identity checks have both succeeded.
type personalLinks struct {
	mu   sync.Mutex
	byID map[string]*personalGrant
}

func (l *personalLinks) get(b mcpBinding) *personalGrant {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.byID[b.ID]
	if entry == nil || entry.digest != agentHash(b) || entry.token == nil || !entry.token.Valid() {
		return nil
	}
	return entry
}

func (g *accessGate) linkCallback(w http.ResponseWriter, r *http.Request, v accessSession) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("state") == "" || q.Get("code") == "" || q.Has("error") || len(r.URL.RawQuery) > 8192 {
		denyUI(w)
		return
	}
	l := v.links
	var binding mcpBinding
	var grant *personalGrant
	entries := g.mcp.catalog()
	l.mu.Lock()
	for _, b := range entries {
		p := l.byID[b.ID]
		if b.OAuth != nil && (v.role == "admin" || v.role == b.Role) && p != nil && p.state == q.Get("state") && p.digest == agentHash(b) && time.Now().Before(p.until) {
			binding, grant = b, p
			p.state = ""
			break
		}
	}
	l.mu.Unlock()
	if grant == nil {
		denyUI(w)
		return
	}
	active := func() bool {
		if g.session(r, false) != v || !time.Now().Before(grant.until) {
			return false
		}
		for _, b := range g.mcp.catalog() {
			if b.ID == binding.ID && agentHash(b) == grant.digest {
				l.mu.Lock()
				defer l.mu.Unlock()
				return l.byID[b.ID] == grant
			}
		}
		return false
	}
	cfg := driveSearch.config(binding.OAuth.ClientID, binding.OAuth.ClientSecret)
	token, ok := driveSearch.authorize(r.Context(), g.mcp.transport, cfg, q.Get("code"), grant.verifier, active)
	user, role := g.profile(r.Context(), v.access)
	if !ok || user != v.user || role != v.role || !active() {
		denyUI(w)
		return
	}
	token.RefreshToken = ""
	l.mu.Lock()
	if l.byID[binding.ID] != grant {
		l.mu.Unlock()
		denyUI(w)
		return
	}
	l.byID[binding.ID] = &personalGrant{digest: grant.digest, token: token, generation: opaque()}
	l.mu.Unlock()
	// Drop the authorization code from the address bar before rendering.
	http.Redirect(w, r, "/hhc/connections/done", http.StatusSeeOther)
}

func (g *accessGate) personalPanel(ctx context.Context, w http.ResponseWriter, v accessSession, b mcpBinding, d map[string]json.RawMessage, owner [32]byte, skill policyRecord, active func() bool) {
	if !active() || v.links == nil {
		denyUI(w)
		return
	}
	l := v.links
	if op := workerString(d, "connection"); op != "" && len(d) == 2 {
		switch op {
		case "forget":
			l.mu.Lock()
			delete(l.byID, b.ID)
			l.mu.Unlock()
			io.WriteString(w, "{}")
		case "connect":
			grant := &personalGrant{digest: agentHash(b), state: opaque(), verifier: oauth2.GenerateVerifier(), until: time.Now().Add(5 * time.Minute)}
			cfg := driveSearch.config(b.OAuth.ClientID, b.OAuth.ClientSecret)
			address := cfg.AuthCodeURL(grant.state, oauth2.S256ChallengeOption(grant.verifier), oauth2.SetAuthURLParam("prompt", "select_account"))
			l.mu.Lock()
			if l.byID == nil {
				l.byID = make(map[string]*personalGrant)
			}
			l.byID[b.ID] = grant
			l.mu.Unlock()
			workerJSON(w, map[string]string{"authorize": address})
		default:
			w.WriteHeader(400)
		}
		return
	}
	grant := l.get(b)
	if grant == nil {
		w.WriteHeader(409)
		return
	}
	question := strings.TrimSpace(workerString(d, "question"))
	args, ok := driveArgs(question)
	if !ok {
		w.WriteHeader(422)
		return
	}
	digest := agentHash(b, skill.Version, skill.Text, args, grant.generation)
	ticket := workerString(d, "ticket")
	if len(d) == 2 && ticket == "" {
		ticket = opaque()
		if _, ok := g.mcp.approvals.exchange(owner, "", agentProposal{digest: digest, ticket: sha256.Sum256([]byte(ticket)), expires: time.Now().Add(2 * time.Minute)}); !ok {
			w.WriteHeader(429)
			return
		}
		workerJSON(w, map[string]any{"label": b.Label, "tool": b.Tool, "ticket": ticket, "args": args})
		return
	}
	if len(d) != 3 || ticket == "" {
		w.WriteHeader(400)
		return
	}
	prior, ok := g.mcp.approvals.exchange(owner, ticket, agentProposal{})
	current := func() bool { return time.Now().Before(prior.expires) && l.get(b) == grant && active() }
	if !ok || digest != prior.digest || !current() {
		w.WriteHeader(409)
		return
	}
	result, ok := driveSearch.read(ctx, g.mcp.transport, grant.token, args, current)
	if !ok {
		w.WriteHeader(502)
		return
	}
	text, ok := driveTitles(result, grant.token)
	if !ok || !current() {
		w.WriteHeader(409)
		return
	}
	workerJSON(w, map[string]any{"result": text, "received": time.Now().UTC()})
}
