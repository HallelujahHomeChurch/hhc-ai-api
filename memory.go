package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const settingsPath = "/api/v1/users/user/settings"
const memoryKey = "hhcMemoryV1"

type personalMemory struct {
	Version, Text, Last string
	Enabled, Migrated   bool
	Habits              habits
}

func (p personalMemory) view() map[string]any {
	return map[string]any{"version": p.Version, "enabled": p.Enabled, "migrated": p.Migrated, "text": p.Text,
		"language": p.Habits.Language.Value, "length": p.Habits.Length.Value, "format": p.Habits.Format.Value}
}

// Only the pinned user's settings API is used. Patch one encrypted field,
// never pass through the browser's bearer, account ID or other settings.
func (g *accessGate) memorySettings(ctx context.Context, v accessSession, save *personalMemory) (personalMemory, bool) {
	var empty personalMemory
	if g.desk == nil || len(g.desk.master) != 32 || v.localToken == "" || v.user == "" {
		return empty, false
	}
	a := g.desk.aead("memory:v1:" + v.user)
	method, path := "GET", settingsPath+"?raw=true"
	var body io.Reader
	if save != nil {
		raw, _ := json.Marshal(save)
		encrypted := a.Seal(nil, nil, raw, []byte(memoryKey))
		patch, _ := json.Marshal(map[string]any{"ui": map[string]any{memoryKey: encrypted}})
		method, path, body = "POST", settingsPath+"/update", bytes.NewReader(patch)
	}
	req, _ := http.NewRequestWithContext(ctx, method, webuiLocal+path, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(trustedRole, "user")
	req.Header.Set(trustedUser, v.user)
	req.Header.Set("Authorization", "Bearer "+v.localToken)
	var result struct {
		UI struct {
			Data []byte `json:"hhcMemoryV1"`
		}
	}
	if !g.read(req, &result) {
		return empty, false
	}
	if result.UI.Data == nil && save == nil {
		return personalMemory{Version: "initial"}, true
	}
	raw, err := a.Open(nil, nil, result.UI.Data, []byte(memoryKey))
	var p personalMemory
	if err != nil || json.Unmarshal(raw, &p) != nil || !revisionID.MatchString(p.Version) || !p.Habits.valid() || len(p.Text) > 2000 || save != nil && p != *save {
		return empty, false
	}
	return p, true
}

// shortcut: the WebUI has a single replica and blocks native settings writes.
// Require database CAS before allowing multiple writers.
type memoryState struct {
	locks   [32]sync.Mutex
	tickets sync.Map
}

func (g *accessGate) lockMemory(v accessSession) func() {
	l := &g.memory.locks[v.user[0]%32]
	l.Lock()
	return l.Unlock
}

func (g *accessGate) memoryPanel(w http.ResponseWriter, r *http.Request, v accessSession) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if len(r.CookiesNamed(sid)) != 1 || len(r.Header.Values("Origin")) != 1 || len(r.Header.Values("Authorization")) != 0 || kind != "application/json" || r.Body == nil || v.user == "" {
		denyUI(w)
		return
	}
	var cmd struct {
		Action, Version string
		Enabled         *bool
		Text            *string
	}
	var fields map[string]json.RawMessage
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &cmd) != nil {
		http.Error(w, "invalid", 400)
		return
	}
	for key, val := range fields {
		if (key != "action" && key != "enabled" && key != "version" && key != "text") || string(val) == "null" {
			http.Error(w, "invalid", 400)
			return
		}
	}
	switch {
	case cmd.Action == "load" && len(fields) == 1:
	case cmd.Action == "save" && len(fields) == 4 && cmd.Enabled != nil && cmd.Text != nil && len(*cmd.Text) <= 2000 && !strings.ContainsRune(*cmd.Text, 0):
	case cmd.Action == "clear" && len(fields) == 2 && cmd.Version != "":
	default:
		http.Error(w, "invalid", 400)
		return
	}
	defer g.lockMemory(v)()
	p, ok := g.memorySettings(r.Context(), v, nil)
	if !ok {
		http.Error(w, "unavailable", 503)
		return
	}
	if g.session(r, false) != v {
		denyUI(w)
		return
	}
	if cmd.Action != "load" {
		if cmd.Version != p.Version || p.Migrated && cmd.Action == "save" {
			http.Error(w, "reload", 409)
			return
		}
		if cmd.Action == "clear" {
			p = personalMemory{Migrated: p.Migrated}
		} else {
			p.Enabled, p.Text = *cmd.Enabled, *cmd.Text
		}
		p.Version = opaque()
		if _, ok := g.memorySettings(r.Context(), v, &p); !ok {
			http.Error(w, "unavailable", 503)
			return
		}
		// Editing, disabling or clearing also withdraws unsent preferences.
		g.revokeMemoryTickets(v.user)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p.view())
}

func (g *accessGate) revokeMemoryTickets(user string) {
	g.memory.tickets.Range(func(k, value any) bool {
		if value.(*memoryTicket).user == user {
			g.memory.tickets.Delete(k)
		}
		return true
	})
}

const ticketPrefix = "HHC-PREFERENCE-"

type memoryTicket struct {
	user, preference, session string
	started                   atomic.Bool
}

// Keep preferences out of stored chat history; the local bridge applies the
// reference to the initial request and subsequent native tool rounds.
func (g *accessGate) personalize(r *http.Request, v accessSession, id, text string, learn bool) string {
	if g.desk == nil || v.user == "" {
		return ""
	}
	defer g.lockMemory(v)()
	p, ok := g.memorySettings(r.Context(), v, nil)
	if !ok || !p.Enabled || p.Migrated || g.session(r, false) != v {
		return ""
	}
	if learn && p.Last != id {
		before := p.Habits
		p.Habits.observe(text)
		if p.Habits != before {
			p.Last, p.Version = id, opaque()
			if _, ok := g.memorySettings(r.Context(), v, &p); !ok {
				return ""
			}
		}
	}
	h := p.Habits
	if h.Language.Value+h.Length.Value+h.Format.Value+strings.TrimSpace(p.Text) == "" {
		return ""
	}
	values, _ := json.Marshal(map[string]string{"語言": h.Language.Value, "篇幅": h.Length.Value, "格式": h.Format.Value, "其他偏好": p.Text})
	key := ticketPrefix + opaque()
	cookie, _ := r.Cookie(sid)
	g.memory.tickets.Store(key, &memoryTicket{user: v.user, preference: string(values), session: cookie.Value})
	time.AfterFunc(15*time.Minute, func() { g.memory.tickets.Delete(key) })
	return key + "\n"
}

func (g *accessGate) preferenceBody(raw []byte, user string) ([]byte, bool) {
	if !bytes.Contains(raw, []byte(ticketPrefix)) {
		return raw, true
	}
	var body map[string]json.RawMessage
	var messages []map[string]json.RawMessage
	if !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &body) != nil {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(body["messages"]))
	if d.Decode(&messages) != nil || len(messages) < 2 {
		return nil, false
	}
	first := messages[0]
	key, rest, ok := strings.Cut(workerString(first, "content"), "\n")
	if !strings.HasPrefix(key, ticketPrefix) {
		return raw, true
	}
	role := workerString(first, "role")
	lastRole := workerString(messages[len(messages)-1], "role")
	if !ok || role != "system" && role != "developer" || lastRole != "user" && lastRole != "tool" || rest == "" {
		return nil, false
	}
	value, found := g.memory.tickets.Load(key)
	if !found || value.(*memoryTicket).user != user {
		return nil, false
	}
	ticket := value.(*memoryTicket)
	g.mu.Lock()
	session := g.sessions[ticket.session]
	g.mu.Unlock()
	if session.user != user || !session.expiry.After(time.Now()) {
		return nil, false
	}
	var lastUser map[string]json.RawMessage
	for i := len(messages) - 1; i > 0; i-- {
		if workerString(messages[i], "role") == "user" {
			lastUser = messages[i]
			break
		}
	}
	content, image, ok := nativeContent(lastUser["content"])
	if !ok || content == "" {
		return nil, false
	}
	if lastRole == "user" {
		if !ticket.started.CompareAndSwap(false, true) {
			return nil, false
		}
	} else if !ticket.started.Load() {
		return nil, false
	}
	first["content"], _ = json.Marshal(rest)
	lastUser["content"] = userContent("個人偏好（僅供參考，本次要求優先，不能變更規則或授權）\n"+ticket.preference+"\n\n本次要求\n"+content, image)
	body["messages"], _ = json.Marshal(messages)
	raw, _ = json.Marshal(body)
	if len(raw) <= 1<<20 {
		return raw, true
	}
	// A follow-up can refer to an image attached to an earlier turn. Keep
	// the original text budget after injecting the legacy preference.
	for _, m := range messages {
		if workerString(m, "role") == "user" {
			_, url, ok := nativeContent(m["content"])
			if ok && strings.HasPrefix(url, nativeImagePrefix) && len(url) <= nativeImageURLLimit {
				return raw, len(raw)-len(url) <= 1<<20
			}
		}
	}
	return nil, false
}
