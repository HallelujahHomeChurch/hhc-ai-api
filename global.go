package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// This is chat configuration, separate from repository instructions.
//
//go:embed chat-policy.md
var defaultPolicy string

//go:embed SOUL.md
var defaultSoul string

// Reserved IDs are outside the public shared-ID grammar. Keep these private
// records disabled, with no grants. Reuse native optimistic version history.
const policyOwner = "hhc-policy-owner@staff.invalid"
const policyID = sharedPrefix + "global-rules"
const policyName = "HHC · AGENTS.md"
const soulPolicyID = sharedPrefix + "soul-rules"
const soulPolicyName = "HHC · SOUL.md"
const policyPath = "/id/" + policyID
const nasPolicyID = sharedPrefix + "nas-rules"
const nasPolicyName = "HHC · NAS AGENTS.md"

type policySpec struct{ id, name, initial string }

func (g *accessGate) rules(scope string) policySpec {
	if scope == "soul" {
		return policySpec{soulPolicyID, soulPolicyName, defaultSoul}
	}
	var guide nasGuide
	if g.nas != nil && g.nas.ro != nil {
		guide = g.nas.ro.guide
	}
	if scope == "nas" {
		return policySpec{nasPolicyID, nasPolicyName, guide.NASRules}
	}
	if guide.GlobalRules == "" {
		guide.GlobalRules = defaultPolicy
	}
	return policySpec{policyID, policyName, guide.GlobalRules}
}

var revisionID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")

type policyRecord struct {
	ID      string            `json:"id"`
	Owner   string            `json:"user_id"`
	Name    string            `json:"name"`
	Active  *bool             `json:"is_active"`
	Grants  []json.RawMessage `json:"access_grants"`
	Version string            `json:"version_id"`
	Text    string            `json:"content"`
}
type policyRevision struct {
	ID      string `json:"id"`
	Created int64  `json:"created_at"`
}
type policyLogin struct {
	sync.Mutex
	owner, token string
	until        time.Time
}

// Reuse only the private loopback session. Never cache the published policy.
func (g *accessGate) policySession(ctx context.Context) (string, string) {
	p := &g.policy
	p.Lock()
	defer p.Unlock()
	if time.Now().Before(p.until) {
		return p.owner, p.token
	}
	token := g.syncRole(ctx, policyOwner, "user")
	if token == "" {
		return "", ""
	}
	id, ok := g.localUser(ctx, accessSession{user: policyOwner, localToken: token})
	if !ok || id == "" {
		return "", ""
	}
	p.owner, p.token, p.until = id, token, time.Now().Add(5*time.Minute)
	return id, token
}
func (g *accessGate) policyAPI(ctx context.Context, token, path string, data, out any) int {
	method := http.MethodGet
	var body io.Reader
	if data != nil {
		b, _ := json.Marshal(data)
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, webuiLocal+skillsPath+path, body)
	if err != nil || token == "" {
		return 0
	}
	r.Header.Set(trustedUser, policyOwner)
	r.Header.Set(trustedRole, "user")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	res, err := g.client.Do(r)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if res.StatusCode == 401 {
		g.policy.Lock()
		if token == g.policy.token {
			g.policy.until = time.Time{}
		}
		g.policy.Unlock()
	}
	if res.StatusCode != 200 {
		return res.StatusCode
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(b) > 65536 || json.Unmarshal(b, out) != nil {
		return 0
	}
	return 200
}

const policyLimit = 12000

func validPolicy(text string) bool { return validPolicySize(text, policyLimit) }
func validPolicySize(text string, limit int) bool {
	return len(text) <= limit && strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0) && utf8.ValidString(text)
}
func (g *accessGate) currentPolicy(ctx context.Context, owner, token string, spec policySpec) (policyRecord, error) {
	var p policyRecord
	switch g.policyAPI(ctx, token, "/id/"+spec.id, nil, &p) {
	case 404:
		return policyRecord{Text: spec.initial, Version: "initial"}, nil
	case 200:
		if p.ID == spec.id && owner != "" && p.Owner == owner && p.Name == spec.name && p.Active != nil && !*p.Active && p.Grants != nil && len(p.Grants) == 0 && validPolicy(p.Text) && revisionID.MatchString(p.Version) && p.Version != "initial" {
			return p, nil
		}
	}
	return policyRecord{}, ErrUnavailable
}
func (g *accessGate) globalText(ctx context.Context) (string, error) {
	return g.policyText(ctx, "global")
}
func (g *accessGate) policyText(ctx context.Context, scope string) (string, error) {
	spec := g.rules(scope)
	if g.policySource == nil {
		return spec.initial, nil
	}
	return g.policySource(ctx, spec)
}
func (g *accessGate) publishedText(ctx context.Context, spec policySpec) (string, error) {
	owner, token := g.policySession(ctx)
	p, e := g.currentPolicy(ctx, owner, token, spec)
	return p.Text, e
}

const soulBoundary = "\n\n以上 SOUL.md 只影響稱呼與語氣。以下 AGENTS.md、NAS 規則及工具限制優先。\n\n"

// Only user-facing conversation and NAS summaries get a persona. Structured
// tool requests still call globalText directly. A preview replaces one document.
func (g *accessGate) chatText(ctx context.Context, draftScope, draft string) (string, error) {
	text := func(scope string) (string, error) {
		if scope == draftScope {
			return draft, nil
		}
		return g.policyText(ctx, scope)
	}
	global, err := text("global")
	if err != nil || !validPolicy(global) {
		return "", ErrUnavailable
	}
	soul, err := text("soul")
	if err != nil || !validPolicy(soul) {
		return "", ErrUnavailable
	}
	return soul + soulBoundary + global, nil
}

func (g *accessGate) globalSettings(w http.ResponseWriter, r *http.Request, v accessSession) {
	w.Header().Set("Cache-Control", "private, no-store")
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if v.role != "admin" || len(r.CookiesNamed(sid)) != 1 || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Origin")) != 1 || len(r.Header.Values("Authorization")) != 0 || kind != "application/json" || r.Body == nil {
		denyUI(w)
		return
	}
	var cmd struct {
		Action, Text, Version, Question, Scope string
		Confirm                                bool
	}
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 60000))
	var fields map[string]json.RawMessage
	if e != nil || !utf8.Valid(raw) || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &cmd) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	for key, raw := range fields {
		if string(raw) == "null" {
			http.Error(w, "invalid field", 400)
			return
		}
		switch key {
		case "action", "text", "version", "question", "confirm":
		case "scope":
			if cmd.Scope != "global" && cmd.Scope != "nas" && cmd.Scope != "soul" {
				http.Error(w, "invalid scope", 400)
				return
			}
		default:
			http.Error(w, "invalid field", 400)
			return
		}
	}
	if cmd.Scope == "" {
		cmd.Scope = "global"
	}
	spec := g.rules(cmd.Scope)
	if !validPolicy(spec.initial) {
		http.Error(w, "invalid scope", 400)
		return
	}
	prefix := "/id/" + spec.id
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	active := func() bool { return g.isCurrentAdmin(ctx, r, v) }
	if !active() {
		denyUI(w)
		return
	}
	fail := func() { http.Error(w, "policy unavailable", 503) }
	reply := func(x any) {
		if !active() {
			denyUI(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(x)
	}
	if cmd.Action == "test" {
		if !cmd.Confirm || !validPolicy(cmd.Text) || g.desk == nil || strings.TrimSpace(cmd.Question) == "" || len(cmd.Question) > 3000 {
			http.Error(w, "invalid preview", 400)
			return
		}
		select {
		case g.desk.slots <- struct{}{}:
			defer func() { <-g.desk.slots }()
		default:
			http.Error(w, "busy", 429)
			return
		}
		var res struct{ Choices []struct{ Message turn } }
		draft, err := g.chatText(ctx, cmd.Scope, cmd.Text)
		if err != nil {
			fail()
			return
		}
		if cmd.Scope == "nas" {
			draft += "\n" + cmd.Text + "\n" + nasAnswerRule
		}
		req := map[string]any{"messages": []turn{{"system", draft}, {"user", cmd.Question}}, "model": alias}
		if !active() {
			denyUI(w)
			return
		}
		if g.desk.post(context.WithValue(ctx, usageUserKey{}, v.user), g.desk.ai+uiBase+"/chat/completions", req, &res) != nil || len(res.Choices) != 1 || res.Choices[0].Message.Role != "assistant" || res.Choices[0].Message.Content == "" {
			fail()
			return
		}
		reply(map[string]string{"answer": res.Choices[0].Message.Content})
		return
	}
	owner, token := g.policySession(ctx)
	p, err := g.currentPolicy(ctx, owner, token, spec)
	if err != nil {
		fail()
		return
	}
	switch cmd.Action {
	case "load":
		var history []policyRevision
		if p.Version != "initial" && g.policyAPI(ctx, token, prefix+"/history", nil, &history) != 200 {
			history = nil
		}
		reply(map[string]any{"version": p.Version, "text": p.Text, "history": history})
	case "history":
		if !revisionID.MatchString(cmd.Version) {
			http.Error(w, "invalid version", 400)
			return
		}
		text := spec.initial
		if cmd.Version != "initial" {
			var prev struct{ Snapshot struct{ Content string } }
			if g.policyAPI(ctx, token, prefix+"/history/"+cmd.Version, nil, &prev) != 200 || !validPolicy(prev.Snapshot.Content) {
				fail()
				return
			}
			text = prev.Snapshot.Content
		}
		reply(map[string]string{"text": text})
	case "publish":
		if !cmd.Confirm || !validPolicy(cmd.Text) {
			http.Error(w, "invalid policy", 400)
			return
		}
		if cmd.Version != p.Version {
			http.Error(w, "version conflict", 409)
			return
		}
		data := map[string]any{"id": spec.id, "name": spec.name, "is_active": false, "access_grants": []string{}}
		path := "/create"
		file := map[string]string{"path": "SKILL.md", "content": cmd.Text}
		if p.Version == "initial" {
			data["files"] = []any{file}
		} else {
			path = prefix + "/update"
			file["op"] = "put"
			data["operations"] = []any{file}
			data["expected_version_id"] = p.Version
		}
		if !active() {
			denyUI(w)
			return
		}
		var saved policyRecord
		code := g.policyAPI(ctx, token, path, data, &saved)
		if code == 409 || code == 400 {
			http.Error(w, "version conflict", 409)
			return
		}
		if code != 200 || saved.ID != spec.id || saved.Version == p.Version {
			fail()
			return
		}
		after, e := g.currentPolicy(ctx, owner, token, spec)
		if e != nil || after.Version != saved.Version || after.Text != cmd.Text {
			fail()
			return
		}
		reply(map[string]string{"version": after.Version})
	default:
		http.Error(w, "invalid action", 400)
	}
}
