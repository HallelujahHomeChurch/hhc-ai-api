package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Engine.IO v4 polling uses an independent session identifier and authenticates
// inside Socket.IO packets. HTTP Authorization alone does not bind that identity.
type pollingSessions struct {
	mu     sync.Mutex
	owners map[string]pollOwner
}
type pollOwner struct {
	tab       string
	until     time.Time
	socketID  string
	pythonACK map[string]time.Time
}

var engineID = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

// A native browser refresh can acknowledge only a UUID request on this socket.
var refreshAck = regexp.MustCompile(`^42[0-9]{1,9}\["session:refresh","[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}"\]$`)

// WebUI v0.14 sends a numeric ack for join. Admit the exact client events
// only. The local socket resolves the user and checks chat membership.
var chatRoomPacket = regexp.MustCompile(`^42[0-9]{0,9}\["events:chat",\{"chat_id":"` + chatUUID + `","data":\{"type":(?:"(?:join|leave|last_read_at)"|"typing","data":\{"typing":(?:true|false)\})\}\}\]$`)

// Browser interaction acknowledgements are accepted only on the owned socket.
var elicitationAck = regexp.MustCompile(`^43[0-9]{1,9}\[(?:\{"action":"accept","content":\{"approve":(?:true|false)\}\}|\{"action":"(?:decline|cancel)"\}|\{"status":"cancelled","answers":\{\}\}|true|false)\]$`)
var socketAckID = regexp.MustCompile(`^[0-9]{1,9}$`)
var pythonChatID = regexp.MustCompile(`^(?:` + chatUUID + `|(?:temporary|local):[a-zA-Z0-9_-]+(?::[a-f0-9-]+)?)$`)

const pollingPath = "/ws/socket.io/"

func (p *pollingSessions) register(res *http.Response, tab string) error {
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 4097))
	var handshake struct{ SID string }
	if e != nil || len(b) < 2 || len(b) > 4096 || b[0] != '0' || json.Unmarshal(b[1:], &handshake) != nil || !engineID.MatchString(handshake.SID) {
		return ErrUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.owners == nil {
		p.owners = map[string]pollOwner{}
	}
	count := 0
	now := time.Now()
	for k, v := range p.owners {
		if !v.until.After(now) {
			delete(p.owners, k)
		} else if v.tab == tab {
			count++
		}
	}
	if _, exists := p.owners[handshake.SID]; exists || count >= 16 || len(p.owners) >= 8192 {
		return ErrUnavailable
	}
	p.owners[handshake.SID] = pollOwner{tab: tab, until: now.Add(90 * time.Second)}
	res.Body = io.NopCloser(bytes.NewReader(b))
	return nil
}
func (p *pollingSessions) owns(s, tab string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.owners[s]
	if v.tab != tab || !v.until.After(time.Now()) {
		return false
	}
	v.until = time.Now().Add(90 * time.Second)
	p.owners[s] = v
	return true
}

func ackPacket(packet, prefix string) (string, string, bool) {
	if !strings.HasPrefix(packet, prefix) {
		return "", "", false
	}
	end := strings.IndexByte(packet, '[')
	if end < len(prefix) || !socketAckID.MatchString(packet[len(prefix):end]) {
		return "", "", false
	}
	return packet[len(prefix):end], packet[end:], true
}

type pythonOwnerKey struct{}

// Upstream forwards the chat's top-level file metadata to the sandbox.
// Rebuild canonical names and IDs under the current owner again before
// letting the client mount them. Browser byte reads still go through P2.
func pythonOwnedFiles(raw json.RawMessage, files *nativeFiles) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var items []any
	if !strictChatDecode(raw, &items) {
		return false
	}
	if len(items) == 0 {
		return true
	}
	refs, ok := files.references(items)
	if !ok {
		return false
	}
	names := map[string]bool{}
	for _, ref := range refs {
		name := ref["name"].(string)
		if names[name] {
			return false
		}
		names[name] = true
	}
	actual, _ := json.Marshal(items)
	expected, _ := json.Marshal(refs)
	return bytes.Equal(actual, expected)
}

func isPythonRPC(raw string) bool {
	var event []json.RawMessage
	var body struct{ Data struct{ Type string } }
	return json.Unmarshal([]byte(raw), &event) == nil && len(event) == 2 &&
		json.Unmarshal(event[1], &body) == nil && body.Data.Type == "execute:python"
}

func pythonExecutionEvent(raw, socket string, files *nativeFiles) bool {
	var event []json.RawMessage
	if !strictChatDecode([]byte(raw), &event) || len(event) != 2 || string(event[0]) != `"events"` {
		return false
	}
	var body struct {
		ChatID    string `json:"chat_id"`
		MessageID string `json:"message_id"`
		Data      struct {
			Type string
			Data struct {
				ID        string
				Code      string
				SessionID string `json:"session_id"`
				Files     json.RawMessage
			}
		}
	}
	return strictChatDecode(event[1], &body) && len(body.ChatID) <= 128 && pythonChatID.MatchString(body.ChatID) &&
		chatKey.MatchString(body.MessageID) && body.Data.Type == "execute:python" && chatKey.MatchString(body.Data.Data.ID) &&
		body.Data.Data.Code != "" && len(body.Data.Data.Code) <= 64<<10 && socket != "" && body.Data.Data.SessionID == socket &&
		pythonOwnedFiles(body.Data.Data.Files, files)
}

// An Engine.IO polling GET carries the Socket.IO connection and acknowledged
// server events. Register only an actual execute:python call on this socket;
// browser-provided ack IDs by themselves never authorize a Python result.
func (p *pollingSessions) observePython(sid, tab, body string, files *nativeFiles) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	owner := p.owners[sid]
	now := time.Now()
	if owner.tab != tab || !owner.until.After(now) {
		return false
	}
	for id, until := range owner.pythonACK {
		if !until.After(now) {
			delete(owner.pythonACK, id)
		}
	}
	for _, packet := range strings.Split(body, "\x1e") {
		if strings.HasPrefix(packet, "40{") {
			var connection struct{ SID string }
			if strictChatDecode([]byte(packet[2:]), &connection) && engineID.MatchString(connection.SID) && owner.socketID != connection.SID {
				owner.socketID = connection.SID
				owner.pythonACK = nil
			}
			continue
		}
		if packet == "41" || packet == "1" {
			owner.socketID = ""
			owner.pythonACK = nil
			continue
		}
		id, raw, ok := ackPacket(packet, "42")
		if !ok || !isPythonRPC(raw) {
			continue
		}
		// File ownership checks perform loopback I/O. Never block other
		// users or resurrect a socket that expired while checking.
		socket := owner.socketID
		p.owners[sid] = owner
		p.mu.Unlock()
		valid := pythonExecutionEvent(raw, socket, files)
		p.mu.Lock()
		owner = p.owners[sid]
		now = time.Now()
		if !valid || owner.tab != tab || owner.socketID != socket || !owner.until.After(now) || len(owner.pythonACK) >= 8 {
			return false
		}
		if owner.pythonACK == nil {
			owner.pythonACK = map[string]time.Time{}
		}
		if _, exists := owner.pythonACK[id]; !exists {
			owner.pythonACK[id] = now.Add(75 * time.Second)
		}
	}
	p.owners[sid] = owner
	return true
}

func (p *pollingSessions) observe(res *http.Response, tab string) error {
	sid := res.Request.URL.Query().Get("sid")
	if res.Request.Method != http.MethodGet || res.StatusCode != http.StatusOK || sid == "" {
		return nil
	}
	const limit = 8 << 20
	if res.ContentLength > limit || res.Header.Get("Content-Encoding") != "" {
		return ErrUnavailable
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit {
		res.Body.Close()
		return ErrUnavailable
	}
	res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(b))
	files, _ := res.Request.Context().Value(pythonOwnerKey{}).(*nativeFiles)
	if !p.observePython(sid, tab, string(b), files) {
		return ErrUnavailable
	}
	return nil
}

func (p *pollingSessions) pythonPending(sid, tab, id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	owner := p.owners[sid]
	_, exists := owner.pythonACK[id]
	return owner.tab == tab && owner.until.After(time.Now()) && exists
}

func (p *pollingSessions) ownsSocket(tab, socket string) bool {
	if !engineID.MatchString(socket) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, owner := range p.owners {
		if owner.tab == tab && owner.socketID == socket && owner.until.After(now) {
			return true
		}
	}
	return false
}

func (p *pollingSessions) consumePython(sid, tab string, ids []string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	owner := p.owners[sid]
	now := time.Now()
	if owner.tab != tab || !owner.until.After(now) {
		return false
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || !owner.pythonACK[id].After(now) {
			return false
		}
		seen[id] = true
	}
	for _, id := range ids {
		delete(owner.pythonACK, id)
	}
	return true
}

func (g *accessGate) polling(r *http.Request, v accessSession) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || q.Get("transport") != "polling" || q.Get("EIO") != "4" || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	for k, values := range q {
		if len(values) != 1 || (k != "transport" && k != "EIO" && k != "sid" && k != "t") {
			return false
		}
	}
	if !q.Has("sid") {
		return r.Method == "GET"
	}
	socket, tab := q.Get("sid"), tabID(r)
	if !g.polls.owns(socket, tab) {
		return false
	}
	if r.Method == "GET" {
		return true
	}
	if r.Method != "POST" || r.Body == nil {
		return false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, pythonAckLimit+1))
	r.Body.Close()
	if e != nil || len(raw) == 0 || len(raw) > pythonAckLimit {
		return false
	}
	packets := strings.Split(string(raw), "\x1e")
	if len(packets) > 16 {
		return false
	}
	var pythonIDs []string
	otherBytes := 0
	for i, m := range packets {
		if id, output, ok := ackPacket(m, "43"); ok && g.polls.pythonPending(socket, tab, id) {
			if !validPythonOutput(output) {
				return false
			}
			pythonIDs = append(pythonIDs, id)
			continue
		}
		otherBytes += len(m) + 1
		if otherBytes > 65536+1 {
			return false
		}
		if chatRoomPacket.MatchString(m) {
			continue
		}
		if m == "1" || m == "3" || m == "41" || refreshAck.MatchString(m) || elicitationAck.MatchString(m) {
			continue
		}
		var token string
		var out []byte
		if strings.HasPrefix(m, "40") {
			var auth struct{ Token string }
			if m != "40" && json.Unmarshal([]byte(m[2:]), &auth) != nil {
				return false
			}
			token = auth.Token
			out, _ = json.Marshal(map[string]string{"token": v.localToken})
		} else if strings.HasPrefix(m, "42") {
			var parts []json.RawMessage
			var event string
			if json.Unmarshal([]byte(m[2:]), &parts) != nil || len(parts) != 2 || json.Unmarshal(parts[0], &event) != nil {
				return false
			}
			switch event {
			case "heartbeat":
				out = []byte(`["heartbeat",{}]`)
			case "usage":
				var data struct{ Model string }
				if json.Unmarshal(parts[1], &data) != nil {
					return false
				}
				if _, ok := chatModel(data.Model); !ok {
					return false
				}
				out, _ = json.Marshal([]any{event, map[string]string{"model": data.Model}})
			case "user-join", "join-channels":
				var data struct{ Auth struct{ Token string } }
				if json.Unmarshal(parts[1], &data) != nil {
					return false
				}
				token = data.Auth.Token
				out, _ = json.Marshal([]any{event, map[string]any{"auth": map[string]string{"token": v.localToken}}})
			default:
				return false
			}
		} else {
			return false
		}
		if token != "" && token != v.localToken {
			check := v
			check.localToken = token
			if !g.currentRole(r.Context(), check) {
				return false
			}
		}
		packets[i] = m[:2] + string(out)
	}
	if len(pythonIDs) != 0 && !g.polls.consumePython(socket, tab, pythonIDs) {
		return false
	}
	body := strings.Join(packets, "\x1e")
	r.Body = io.NopCloser(strings.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	return true
}
