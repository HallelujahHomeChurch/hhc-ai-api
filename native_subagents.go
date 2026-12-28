package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"time"
)

const (
	nativeRunHeader    = "X-HHC-Native-Run"
	nativeChildHeader  = "X-HHC-Native-Child"
	nativeChildInspect = "/api/v1/subagents/hhc-validate"
)

var nativeRunKey = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")
var nativeDelegation = regexp.MustCompile("^deleg_[0-9a-f]{8}$")

type nativeRunGrant struct {
	cookie, user, localID, role, parent, turn string
	expiry                                    time.Time
	children                                  map[string]string
}

type nativeChildIdentity struct {
	UserID     string `json:"user_id"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	Type       string `json:"type"`
	Binding    string `json:"binding"`
	Parent     string `json:"parent"`
	ParentTurn string `json:"parent_turn"`
	Child      string `json:"child"`
	ChildTurn  string `json:"child_turn"`
	Delegation string `json:"delegation"`
}

func nativeRunBinding(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// Called only after the normal Account and saved-turn admission. The raw
// capability goes to the pinned local WebUI server, never to the browser.
func (g *accessGate) issueNativeRun(r *http.Request, v accessSession, localID, parent, turn string) {
	if !g.subagents || !chatKey.MatchString(turn) || (parent != "" && !chatKey.MatchString(parent)) || localID == "" {
		return
	}
	c, err := r.Cookie(sid)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if g.sessions[c.Value] != v || v.access == "" || !now.Before(v.expiry) {
		return
	}
	if g.nativeRuns == nil {
		g.nativeRuns = make(map[string]*nativeRunGrant)
	}
	count := 0
	for key, grant := range g.nativeRuns {
		if !now.Before(grant.expiry) || g.sessions[grant.cookie].access == "" {
			delete(g.nativeRuns, key)
			continue
		}
		if grant.cookie == c.Value {
			if grant.turn == turn {
				return
			}
			count++
		}
	}
	if len(g.nativeRuns) >= 256 || count >= 4 {
		return
	}
	key := opaque()
	g.nativeRuns[nativeRunBinding(key)] = &nativeRunGrant{
		cookie: c.Value, user: v.user, localID: localID, role: v.role, parent: parent, turn: turn,
		expiry: minTime(v.expiry, now.Add(90*time.Second)), children: map[string]string{},
	}
	r.Header.Set(nativeRunHeader, key)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (g *accessGate) cancelNativeRuns(r *http.Request, chat string) {
	c, err := r.Cookie(sid)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, grant := range g.nativeRuns {
		if grant.cookie == c.Value && (grant.parent == chat || grant.children[chat] != "") {
			delete(g.nativeRuns, key)
		}
	}
}

// A child carries a distinct server-minted JWT. Only WebUI's own verification
// endpoint is trusted to interpret it, including auth/session_stamp revocation.
// The local capability independently binds it to exactly one HHC browser run.
func (g *accessGate) nativeChildPrincipal(r *http.Request) (nativeMCPPrincipal, bool) {
	invalid := nativeMCPPrincipal{}
	keys, tokens := r.Header.Values(nativeRunHeader), r.Header.Values(nativeChildHeader)
	if !g.subagents || len(keys) != 1 || !nativeRunKey.MatchString(keys[0]) || len(tokens) != 1 ||
		len(tokens[0]) < 32 || len(tokens[0]) > 8192 {
		return invalid, false
	}
	if r.URL.Path == "/mcp" {
		h := r.Header.Values("Authorization")
		if len(h) != 1 || h[0] != "Bearer "+tokens[0] {
			return invalid, false
		}
	}
	binding := nativeRunBinding(keys[0])
	g.mu.Lock()
	grant := g.nativeRuns[binding]
	if grant == nil || !time.Now().Before(grant.expiry) {
		g.mu.Unlock()
		return invalid, false
	}
	v := g.sessions[grant.cookie]
	p := nativeMCPPrincipal{g: g, cookie: grant.cookie, session: v, child: binding}
	localID, parent, turn := grant.localID, grant.parent, grant.turn
	g.mu.Unlock()
	if v.user != grant.user || v.role != grant.role || !p.active(r.Context()) {
		return invalid, false
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, webuiLocal+nativeChildInspect, nil)
	req.Header.Set("Authorization", "Bearer "+tokens[0])
	var child nativeChildIdentity
	owner, verified := g.localUser(r.Context(), v)
	if !verified || owner != localID || !g.read(req, &child) || child.Type != "subagent" || child.Binding != binding ||
		child.UserID != localID || child.Email != v.user || child.Role != "user" || child.ParentTurn != turn ||
		!chatKey.MatchString(child.Parent) || !chatKey.MatchString(child.Child) || !chatKey.MatchString(child.ChildTurn) ||
		!nativeDelegation.MatchString(child.Delegation) || child.Parent == child.Child ||
		(parent != "" && parent != child.Parent) ||
		!g.historyAccess(r, v, localID)(child.Parent) || !p.active(r.Context()) {
		return invalid, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.nativeRuns[binding] != grant || g.sessions[p.cookie] != v || !time.Now().Before(grant.expiry) ||
		(grant.parent != "" && grant.parent != child.Parent) {
		return invalid, false
	}
	if existing := grant.children[child.Child]; existing != "" && existing != child.Delegation {
		return invalid, false
	} else if existing == "" && len(grant.children) >= 2 {
		return invalid, false
	}
	grant.parent = child.Parent
	grant.children[child.Child] = child.Delegation
	return p, true
}

func (p nativeMCPPrincipal) childPresentLocked() bool {
	if p.child == "" {
		return true
	}
	grant := p.g.nativeRuns[p.child]
	return grant != nil && grant.cookie == p.cookie && grant.user == p.session.user && grant.role == p.session.role &&
		time.Now().Before(grant.expiry)
}

func nativeChildHeaders(r *http.Request) bool {
	return len(r.Header.Values(nativeRunHeader)) != 0 || len(r.Header.Values(nativeChildHeader)) != 0
}

func (p nativeMCPPrincipal) childReadOnly() bool { return p.child != "" }

func (p nativeMCPPrincipal) checkedActor(ctx context.Context) string {
	if !p.active(ctx) {
		return ""
	}
	return p.session.user
}

// The pinned children panel opens a native /c/<child> tab. Persist only an
// owned internal child of the current parent, without arbitrary page links.
func (g *accessGate) nativeChildView(r *http.Request, v accessSession, localID, parent, child string) bool {
	if localID == "" || !chatKey.MatchString(parent) || !chatKey.MatchString(child) || parent == child {
		return false
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, webuiLocal+historyPath+child, nil)
	req.Header.Set("Authorization", "Bearer "+v.localToken)
	req.Header.Set(trustedUser, v.user)
	req.Header.Set(trustedRole, "user")
	res, err := g.client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var row struct {
		ID     string
		Owner  string  `json:"user_id"`
		Share  *string `json:"share_id"`
		Folder *string `json:"folder_id"`
		Meta   struct {
			Internal   bool
			Type, Mode string
			Parent     string `json:"parent_chat_id"`
			Fork       string `json:"forked_from"`
		}
	}
	return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&row) == nil &&
		row.ID == child && row.Owner == localID && row.Share == nil && row.Folder == nil &&
		row.Meta.Internal && row.Meta.Type == "subagent" && row.Meta.Mode == "foreground" && row.Meta.Parent == parent && row.Meta.Fork == ""
}
