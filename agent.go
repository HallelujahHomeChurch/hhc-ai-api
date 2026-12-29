package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// The model has no tools, client credentials or access to this handler. Input
// only chooses a reviewed operation. No path, body or version comes from it.
type agentInput struct {
	Tool   string            `json:"tool"`
	Values map[string]string `json:"values"`
	Ticket string            `json:"ticket"`
}
type agentTool struct {
	ID, Label, Fields string
	permissions       string
}
type agentChoice struct{ ID, Label string }
type agentChange struct {
	Method, Path string
	Body         agentRow
	Codes        []string
	Version      int64
	Key          string
	Expected     agentRow
}
type agentPreview struct {
	Summary  []string
	Change   agentChange
	Evidence any
}
type agentProposal struct {
	owner, ticket, digest [32]byte
	expires               time.Time
	operation, printID    string
	line                  agentRow
	nasWrite              *nasRWPlan
}
type agentProposals struct {
	mu        sync.Mutex
	bySession map[[32]byte]agentProposal
}

func (p *agentProposals) exchange(owner [32]byte, ticket string, proposal agentProposal) (agentProposal, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bySession == nil {
		p.bySession = make(map[[32]byte]agentProposal)
	}
	for k, v := range p.bySession {
		if !v.expires.After(time.Now()) {
			delete(p.bySession, k)
		}
	}
	if ticket != "" {
		k := sha256.Sum256([]byte(ticket))
		v, ok := p.bySession[k]
		if !ok || v.owner != owner {
			return agentProposal{}, false
		}
		delete(p.bySession, k)
		return v, true
	}
	nasPlans := 0
	for k, v := range p.bySession {
		if v.owner == owner {
			delete(p.bySession, k)
		} else if v.nasWrite != nil {
			nasPlans++
		}
	}
	// NAS proposals retain bounded original and proposed file bytes until the
	// native form is consumed or expires. Keep their aggregate memory small.
	if len(p.bySession) >= 512 || (proposal.nasWrite != nil && nasPlans >= 16) {
		return agentProposal{}, false
	}
	proposal.owner = owner
	p.bySession[proposal.ticket] = proposal
	return proposal, true
}
func agentHash(values ...any) [32]byte {
	raw, _ := json.Marshal(values)
	return sha256.Sum256(raw)
}

type agentRow map[string]any

func (m agentRow) str(k string) string { v, _ := m[k].(string); return v }
func (m agentRow) num(k string) int64 {
	v, _ := m[k].(json.Number)
	n, err := v.Int64()
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
func (m agentRow) row(k string) agentRow { v, _ := m[k].(map[string]any); return v }
func (m agentRow) arr(k string) []any    { v, _ := m[k].([]any); return v }
func (m agentRow) has(k, s string) bool  { return slices.Contains(m.arr(k), any(s)) }
func (m agentRow) pick(keys string) agentRow {
	out := agentRow{}
	for _, k := range strings.Fields(keys) {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
func agentRows(raw any) []agentRow {
	rows, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]agentRow, 0, len(rows))
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			return nil
		}
		out = append(out, m)
	}
	return out
}
func agentFind(rows []agentRow, k, value string) agentRow {
	var result agentRow
	for _, m := range rows {
		if m.str(k) == value {
			if result != nil {
				return nil
			}
			result = m
		}
	}
	return result
}

type agentJob struct {
	g               *accessGate
	r               *http.Request
	v               accessSession
	native          *nativeMCPPrincipal
	delegatedToken  string
	tool            agentTool
	values          map[string]string
	profile, grants agentRow
	meta            agentRow
	proposal        agentProposal
	failed          bool
}

const adminAPI = "https://admin.alive.org.tw/api"
const accountAdmin = "/account/v1/admin"
const opsBase = "/admin/operations/"
const lineBase = "/line/harness/admin"

var agentID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,255}$`)
var unsafeAgentText = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f\x{202a}-\x{202e}\x{2066}-\x{2069}]`)

func (j *agentJob) request(change agentChange) any {
	if j.failed {
		return nil
	}
	j.failed = true
	var in io.Reader
	if len(change.Codes) > 0 {
		body, err := json.Marshal(change.Codes)
		if err != nil {
			return nil
		}
		in = bytes.NewReader(body)
	} else if change.Body != nil {
		body, err := json.Marshal(change.Body)
		if err != nil {
			return nil
		}
		in = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(j.r.Context(), change.Method, adminAPI+change.Path, in)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+j.accessToken())
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if change.Version > 0 {
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, change.Version))
	}
	if change.Key != "" {
		req.Header.Set("Idempotency-Key", change.Key)
		req.GetBody = nil // do not allow a transport retry of a human-confirmed write
	}
	client := *j.g.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 50 * time.Second
	if change.Method == "POST" && change.Path == accountAdmin+"/rbac/roles" && !roleCSRF(&client, req) {
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if err != nil || len(raw) > 8<<20 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil || dec.Decode(new(any)) != io.EOF || value == nil {
		return nil
	}
	if strings.HasPrefix(change.Path, "/admin/") && !strings.HasPrefix(change.Path, opsBase) && !strings.HasPrefix(change.Path, "/admin/audit/") && !strings.HasPrefix(change.Path, "/admin/donations/") {
		obj, _ := value.(map[string]any)
		j.meta = agentRow(obj).row("meta")
		value = obj["data"]
		if value == nil {
			return nil
		}
	}
	j.failed = false
	return value
}
func (j *agentJob) accessToken() string {
	if j.native != nil {
		return j.delegatedToken
	}
	return j.v.access
}
func (j *agentJob) get(path string) any { return j.request(agentChange{Method: "GET", Path: path}) }
func (j *agentJob) detail(path string) agentRow {
	m, ok := j.get(path).(map[string]any)
	if !ok {
		j.failed = true
	}
	return m
}
func (j *agentJob) permission(code string) bool {
	return j.profile.has("roles", "admin") || j.profile.has("permissions", code) || j.profile.has("permissions", "*")
}
func (j *agentJob) scope(role, unit string) bool {
	for _, grant := range agentRows(j.grants["orgRoles"]) {
		if grant.str("role") == role && (unit == "" || grant.row("orgUnit").str("id") == unit) {
			return true
		}
	}
	return false
}
func (j *agentJob) allowed(t agentTool) bool {
	for _, code := range strings.Fields(t.permissions) {
		if code == "admin" {
			if !j.profile.has("roles", "admin") {
				return false
			}
			continue
		}
		permission, role, scoped := strings.Cut(code, "|")
		if scoped && j.grants.str("version") == "" && j.grants.num("version") == 0 {
			return false
		}
		if !j.permission(permission) && (role == "" || !j.scope(role, "")) {
			return false
		}
	}
	return true
}
func (j *agentJob) authorize(scoped bool) bool {
	req, _ := http.NewRequestWithContext(j.r.Context(), "GET", accountBase+"/me", nil)
	req.Header.Set("Authorization", "Bearer "+j.accessToken())
	var p agentRow
	if !j.g.read(req, &p) || p.str("id")+"@staff.invalid" != j.v.user || p["is_active"] != true || p["is_email_verified"] != true || !p.has("roles", "admin") {
		return false
	}
	j.profile = p
	if scoped {
		j.grants = j.detail("/operations/me/access")
	}
	if j.native != nil {
		return !j.failed && j.native.active(j.r.Context()) && j.v.role == "admin" && j.delegatedToken != ""
	}
	return !j.failed && j.g.session(j.r, false) == j.v && j.v.role == "admin" && j.v.access != ""
}
func (j *agentJob) binding() [32]byte {
	return agentHash(j.profile.pick("id roles permissions"), j.grants)
}

func agentFields(tool agentTool, v map[string]string) bool {
	fields := strings.Fields(tool.Fields)
	if len(v) != len(fields) {
		return false
	}
	for _, field := range fields {
		value, ok := v[field]
		max := 200
		switch field {
		case "body":
			max = 100000
		case "description":
			max = 5000
		case "id":
			max = 255
		case "pdf":
			max = 511
		}
		if !ok || strings.TrimSpace(value) != value || unsafeAgentText.MatchString(value) || utf8.RuneCountInString(value) > max {
			return false
		}
		if field != "body" && field != "description" && strings.ContainsAny(value, "\r\n") {
			return false
		}
		if field == "id" && !agentID.MatchString(value) {
			return false
		}
		if value == "" && field != "description" && !(tool.ID == "news.update" && (field == "body" || field == "title")) {
			return false
		}
	}
	return true
}

func (g *accessGate) agent(w http.ResponseWriter, r *http.Request, v accessSession) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != "POST" || r.URL.RawQuery != "" || v.role != "admin" || r.Header.Get("Origin") != g.origin || r.Header.Get("Content-Encoding") != "" {
		denyUI(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	reject := func() { http.Error(w, "Review unavailable", http.StatusUnprocessableEntity) }
	var input agentInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 420000))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
		reject()
		return
	}
	j := agentJob{g: g, r: r.WithContext(ctx), v: v, values: input.Values}
	for _, t := range agentTools {
		if t.ID == input.Tool {
			j.tool = t
			break
		}
	}
	op := strings.TrimPrefix(r.URL.Path, "/hhc/agent/")
	send := func(a any) { json.NewEncoder(w).Encode(a) }
	if op == "tools" {
		tools := j.availableTools()
		if tools == nil {
			reject()
			return
		}
		send(agentRow{"tools": tools})
		return
	}
	if j.tool.ID == "" || (op != "choices" && op != "preview" && op != "confirm" && op != "suggest") {
		reject()
		return
	}
	owner := agentHash(v.user, v.access, v.localToken, tabID(r))
	if op == "confirm" {
		if input.Ticket == "" {
			reject()
			return
		}
		prior, ok := g.proposals.exchange(owner, input.Ticket, agentProposal{})
		if !ok {
			reject()
			return
		}
		j.proposal = prior
	} else {
		if input.Ticket != "" {
			reject()
			return
		}
		j.proposal.operation = uuid.NewString()
	}
	scoped := strings.Contains(j.tool.permissions, "|")
	if !j.authorize(scoped) || !j.allowed(j.tool) {
		reject()
		return
	}
	before := j.binding()
	if op == "suggest" {
		topic, verb, _ := strings.Cut(j.tool.ID, ".")
		if verb == "foreign" {
			verb = "translate"
		}
		codes := []string{"agent", topic, "op_" + verb}
		if topic == "news" && (verb == "create" || verb == "update") && j.values["intent"] == "draft" {
			codes = []string{"agent", "news", "draft", map[string]string{"create": "setup", "update": "edit"}[verb]}
		}
		result, _ := j.request(agentChange{Method: "POST", Path: "/admin/staff-assistant/suggest", Codes: codes}).(map[string]any)
		suggestion := agentRow(result)
		if !j.failed && suggestion.num("version") == 1 && len(result) == 2 && j.authorize(scoped) && before == j.binding() {
			id := j.tool.ID
			if codes[2] == "draft" && (suggestion.str("task") == "news.op_create" || suggestion.str("task") == "news.op_update") {
				id = strings.Replace(suggestion.str("task"), ".op_", ".", 1)
			} else if suggestion.str("task") != topic+".op_"+verb {
				reject()
				return
			}
			send(agentRow{"tool": id})
			return
		}
		reject()
		return
	}

	options := j.choices()
	if j.failed {
		reject()
		return
	}
	if op == "choices" {
		if !j.authorize(scoped) || j.binding() != before {
			reject()
			return
		}
		send(agentRow{"options": options})
		return
	}
	if !agentFields(j.tool, j.values) {
		reject()
		return
	}
	if options != nil {
		key := "id"
		if strings.HasPrefix(j.tool.ID, "bulletins.") {
			key = "pdf"
		}
		matches := 0
		for _, choice := range options {
			if choice.ID == j.values[key] {
				matches++
			}
		}
		if matches != 1 {
			reject()
			return
		}
	}
	preview := j.prepare()
	if j.failed || len(preview.Summary) == 0 || !j.authorize(scoped) || before != j.binding() || !j.allowed(j.tool) {
		reject()
		return
	}
	if preview.Change.Method == "" {
		if op != "preview" {
			reject()
			return
		}
		send(agentRow{"summary": preview.Summary})
		return
	}
	digest := agentHash(before, j.tool.ID, j.values, preview)
	if op == "preview" {
		ticket := opaque()
		j.proposal.ticket = sha256.Sum256([]byte(ticket))
		j.proposal.digest = digest
		j.proposal.expires = time.Now().Add(2 * time.Minute)
		if _, ok := g.proposals.exchange(owner, "", j.proposal); !ok {
			reject()
			return
		}
		send(agentRow{"summary": preview.Summary, "ticket": ticket})
		return
	}
	if digest != j.proposal.digest || !time.Now().Before(j.proposal.expires) {
		reject()
		return
	}
	// A lost response may mean success. Never retry or issue another write.
	result, _ := j.request(preview.Change).(map[string]any)
	summary := j.receipt(preview, agentRow(result))
	if j.failed || len(summary) == 0 || !j.authorize(scoped) || !j.allowed(j.tool) {
		http.Error(w, "Outcome unknown", 502)
		return
	}
	send(agentRow{"summary": summary})
}

// Account admin mutations use the same signed double-submit contract as the
// console. Use a fresh isolated pair, never cookies from the WebUI browser.
func roleCSRF(client *http.Client, req *http.Request) bool {
	fetch, err := http.NewRequestWithContext(req.Context(), "GET", adminAPI+"/account/v1/csrf-token", nil)
	if err != nil {
		return false
	}
	res, err := client.Do(fetch)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var v struct {
		Token string `json:"csrf_token"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&v) != nil || v.Token == "" {
		return false
	}
	for _, c := range res.Cookies() {
		if c.Name == "__csrf_token" && c.Value == v.Token {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
			req.Header.Set("X-CSRF-Token", c.Value)
			return true
		}
	}
	return false
}

func (j agentJob) availableTools() []agentTool {
	if !j.authorize(false) {
		return nil
	}
	// A separate look-up keeps account and content tools available when
	// Operations is offline. All scoped tools require a valid snapshot.
	ops := j
	j.grants = ops.detail("/operations/me/access")
	if !j.authorize(false) {
		return nil
	}
	tools := []agentTool{}
	for _, t := range agentTools {
		if j.allowed(t) {
			tools = append(tools, t)
		}
	}
	return tools
}
