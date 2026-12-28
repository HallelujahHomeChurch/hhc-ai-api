package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const nasPrefix = "/hhc/nas/"

var nasTab = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

type nasWorkspace struct {
	ro       *nasRO
	root     string
	tr       http.RoundTripper
	slots    chan struct{}
	mu       sync.Mutex
	entries  map[nasKey]*nasEntry
	closed   map[nasKey]time.Time
	attempts []nasAttempt
}
type nasKey struct{ cookie, tab string }
type nasAttempt struct {
	user string
	at   time.Time
}
type nasEntry struct {
	user    string
	life    context.Context
	cancel  context.CancelFunc
	session *nasSession
	busy    bool
	// Protected by nasWorkspace.mu, including expiry and cancellation.
	preview nasPreview
}

func (g *accessGate) initNAS() error {
	ro, err := loadNASRO()
	if err != nil {
		return err
	}
	switch os.Getenv("NAS_FILES_ENABLED") {
	case "", "false":
		return nil
	case "true":
	default:
		return ErrUnavailable
	}
	root := os.Getenv("NAS_FILES_ROOT")
	if (ro == nil && !nasPath(root)) || g.desk == nil {
		return ErrUnavailable
	}
	tr, err := newNASFileTransport()
	if err != nil {
		return ErrUnavailable
	}
	g.nas = newNASWorkspace(root, tr)
	g.nas.ro = ro
	return nil
}
func newNASWorkspace(root string, tr http.RoundTripper) *nasWorkspace {
	return &nasWorkspace{root: root, tr: tr, entries: map[nasKey]*nasEntry{}, closed: map[nasKey]time.Time{}, slots: make(chan struct{}, 4)}
}

// Never wait for a remote operation while holding the gate or registry lock.
// Locally revoke first. Session cancellation independently triggers DSM logout.
func (n *nasWorkspace) remove(k nasKey, e *nasEntry) {
	if n.entries[k] != e {
		return
	}
	delete(n.entries, k)
	e.preview = nasPreview{}
	e.cancel()
	if e.session != nil {
		e.session.cancel()
	}
}
func (n *nasWorkspace) revoke(cookie string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, e := range n.entries {
		if k.cookie == cookie {
			n.remove(k, e)
		}
	}
}
func (n *nasWorkspace) logout(k nasKey, expiry time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e := n.entries[k]; e != nil {
		n.remove(k, e)
	}
	// Block late arrivals, including logins still waiting for Account admission.
	for key, end := range n.closed {
		if !end.After(time.Now()) {
			delete(n.closed, key)
		}
	}
	if len(n.closed) >= 1024 {
		return false
	}
	n.closed[k] = expiry
	return true
}

func (n *nasWorkspace) reserve(k nasKey, v accessSession) (*nasEntry, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	if n.closed[k].After(now) {
		return nil, 401
	}
	if n.entries[k] != nil || len(n.entries) >= 32 {
		return nil, 429
	}
	count := 0
	for _, e := range n.entries {
		if e.user == v.user {
			count++
		}
	}
	if count >= 2 {
		return nil, 429
	}
	recent := n.attempts[:0]
	count = 0
	for _, a := range n.attempts {
		if now.Sub(a.at) < time.Minute {
			recent = append(recent, a)
			if a.user == v.user {
				count++
			}
		}
	}
	n.attempts = recent
	if count >= 3 || len(recent) >= 24 {
		return nil, 429
	}
	n.attempts = append(recent, nasAttempt{v.user, now})
	expiry := now.Add(10 * time.Minute)
	if v.expiry.Before(expiry) {
		expiry = v.expiry
	}
	life, cancel := context.WithDeadline(context.Background(), expiry)
	e := &nasEntry{user: v.user, life: life, cancel: cancel, busy: true}
	n.entries[k] = e
	context.AfterFunc(life, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.remove(k, e)
	})
	return e, 0
}

func (g *accessGate) nasActive(k nasKey, v accessSession) func(context.Context) bool {
	// Capture the server-side binding only. Never retain the browser request,
	// credentials, or body in a callback.
	current := func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.nas.admits(v) && g.sessions[k.cookie] == v && time.Now().Before(v.expiry)
	}
	return func(ctx context.Context) bool {
		if ctx.Err() != nil || !current() {
			return false
		}
		user, role := g.profile(ctx, v.access)
		if user != v.user || role != v.role || !g.currentRole(ctx, v) {
			g.nas.revoke(k.cookie)
			return false
		}
		return ctx.Err() == nil && current()
	}
}

func (n *nasWorkspace) nasInput(w http.ResponseWriter, r *http.Request, op string) (map[string]string, bool) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		return nil, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	defer clear(raw)
	var fields map[string]*string
	if err != nil || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	m := map[string]string{}
	for k, v := range fields {
		if v == nil || strings.ContainsRune(*v, 0) {
			return nil, false
		}
		m[k] = *v
	}
	if !nasTab.MatchString(m["tab"]) {
		return nil, false
	}
	switch op {
	case "login":
		if n.ro != nil {
			return m, len(m) == 2 && slices.Contains(n.ro.roots, m["root"])
		}
		_, otp := m["otp"]
		return m, (len(m) == 3 || len(m) == 4 && otp) && strings.TrimSpace(m["account"]) != "" && len(m["account"]) <= 256 && m["password"] != "" && len(m["password"]) <= 1024 && len(m["otp"]) <= 32
	case "check", "logout":
		return m, len(m) == 1
	case "search":
		q := strings.TrimSpace(m["query"])
		return m, len(m) == 2 && validNASQuery(q)
	case "dismiss":
		return m, n.ro != nil && len(m) == 2 && nasToken.MatchString(m["preview"])
	case "ask":
		return m, n.ro != nil && len(m) == 4 && m["confirm"] == "send" && nasToken.MatchString(m["preview"]) &&
			len(m["question"]) <= 4000 && strings.TrimSpace(m["question"]) != ""
	case "read":
		return m, len(m) == 2 && nasToken.MatchString(m["handle"])
	}
	return nil, false
}

func (g *accessGate) nasAPI(w http.ResponseWriter, r *http.Request, v accessSession) {
	n := g.nas
	w.Header().Set("X-Content-Type-Options", "nosniff")
	cookies := r.CookiesNamed(sid)
	binding := r.Header.Values("X-Document-Session")
	if !n.admits(v) || g.desk == nil || (v.role != "user" && v.role != "admin") || len(cookies) != 1 || r.Method != "POST" || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != g.origin || len(r.Header.Values("Content-Encoding")) != 0 || len(binding) != 1 || binding[0] != tabID(r) {
		denyUI(w)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, nasPrefix)
	m, ok := n.nasInput(w, r, op)
	if !ok {
		w.WriteHeader(400)
		return
	}
	k := nasKey{cookies[0].Value, m["tab"]}
	w.Header().Set("Content-Type", "application/json")
	if op == "logout" {
		if !n.logout(k, v.expiry) {
			g.session(r, true)
			denyUI(w)
			return
		}
		io.WriteString(w, "{}")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 85*time.Second)
	defer cancel()
	if op != "check" {
		select {
		case n.slots <- struct{}{}:
			defer func() { <-n.slots }()
		default:
			w.WriteHeader(429)
			return
		}
	}
	var e *nasEntry
	var p nasPreview
	var s *nasSession
	if op == "login" {
		var status int
		e, status = n.reserve(k, v)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
	} else {
		n.mu.Lock()
		e = n.entries[k]
		if e == nil || e.user != v.user || e.session == nil || e.session.life.Err() != nil || e.life.Err() != nil {
			n.mu.Unlock()
			w.WriteHeader(401)
			return
		}
		if n.ro != nil && (!e.session.service || !slices.Contains(n.ro.roots, e.session.root)) {
			n.remove(k, e)
			n.mu.Unlock()
			w.WriteHeader(401)
			return
		}
		if op == "dismiss" {
			if e.preview.id == m["preview"] {
				e.preview = nasPreview{}
			}
			n.mu.Unlock()
			io.WriteString(w, "{}")
			return
		}
		if op != "check" && e.busy {
			n.mu.Unlock()
			w.WriteHeader(429)
			return
		}
		if op == "ask" {
			p = e.preview
			if !e.session.service || p.id != m["preview"] || p.id == "" {
				n.mu.Unlock()
				w.WriteHeader(409)
				return
			}
		}
		if op != "check" {
			// Consume before any remote call, including ambiguous failures.
			e.preview = nasPreview{}
			e.busy = true
		}
		s = e.session
		n.mu.Unlock()
	}
	if op != "check" {
		defer func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			e.busy = false
			if e.session == nil {
				n.remove(k, e)
			}
		}()
	}
	stop := context.AfterFunc(e.life, cancel)
	defer stop()
	expiry, _ := e.life.Deadline()
	result := map[string]any{"expires": expiry.Unix()}
	var err error
	owner := v.user + "|" + binding[0] + "|" + k.tab
	switch op {
	case "login":
		root, account, password := n.root, m["account"], m["password"]
		if n.ro != nil {
			root, account = m["root"], "svc-hhc-ai-ro"
			password, err = n.ro.password()
			if err != nil {
				w.WriteHeader(503)
				return
			}
		}
		s, err = openNAS(ctx, n.tr, root, owner, account, password, m["otp"], expiry, g.nasActive(k, v), n.ro != nil)
		if err != nil {
			w.WriteHeader(401)
			return
		}
		n.mu.Lock()
		if n.entries[k] != e || e.life.Err() != nil {
			n.mu.Unlock()
			s.cancel()
			w.WriteHeader(401)
			return
		}
		e.session = s
		context.AfterFunc(s.life, e.cancel)
		n.mu.Unlock()
	case "search":
		if s.service {
			var out nasToolResult
			out, err = s.nasTool(ctx, g.desk, owner, "nas_search", m["query"])
			result["files"] = out.Files
		} else {
			result["files"], err = s.search(ctx, owner, m["query"])
		}
	case "read", "ask":
		select {
		case g.desk.slots <- struct{}{}:
			defer func() { <-g.desk.slots }()
		default:
			w.WriteHeader(429)
			return
		}
		if op == "ask" {
			result["answer"], err = g.askNAS(context.WithValue(ctx, usageUserKey{}, v.user), s, owner, p, m["question"])
			break
		}
		if s.service {
			var out nasToolResult
			out, err = s.nasTool(ctx, g.desk, owner, "nas_read", m["handle"])
			if err == nil {
				result["text"] = out.Text
				result["preview"] = n.stagePreview(k, e, out.Text)
			}
		} else {
			result["text"], err = s.readText(ctx, g.desk, owner, m["handle"])
		}
	}
	if err != nil {
		if e.life.Err() != nil || s.life.Err() != nil {
			w.WriteHeader(401)
		} else {
			w.WriteHeader(503)
		}
		return
	}
	if !s.allowed(ctx) || e.life.Err() != nil {
		w.WriteHeader(401)
		return
	}
	json.NewEncoder(w).Encode(result)
}
