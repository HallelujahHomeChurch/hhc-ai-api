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
	tab   string
	until time.Time
}

var engineID = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

// A native browser refresh can acknowledge only a UUID request on this socket.
var refreshAck = regexp.MustCompile(`^42[0-9]{1,9}\["session:refresh","[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}"\]$`)

// WebUI v0.14 sends a numeric ack for join. Admit the exact client events
// only. The local socket resolves the user and checks chat membership.
var chatRoomPacket = regexp.MustCompile(`^42[0-9]{0,9}\["events:chat",\{"chat_id":"` + chatUUID + `","data":\{"type":(?:"(?:join|leave|last_read_at)"|"typing","data":\{"typing":(?:true|false)\})\}\}\]$`)

// Browser interaction acknowledgements are accepted only on the owned socket.
var elicitationAck = regexp.MustCompile(`^43[0-9]{1,9}\[(?:\{"action":"accept","content":\{"approve":(?:true|false)\}\}|\{"action":"(?:decline|cancel)"\}|\{"status":"cancelled","answers":\{\}\}|true|false)\]$`)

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
	p.owners[handshake.SID] = pollOwner{tab, now.Add(90 * time.Second)}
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
	p.owners[s] = pollOwner{tab, time.Now().Add(90 * time.Second)}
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
	if !g.polls.owns(q.Get("sid"), tabID(r)) {
		return false
	}
	if r.Method == "GET" {
		return true
	}
	if r.Method != "POST" || r.Body == nil {
		return false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 65537))
	r.Body.Close()
	if e != nil || len(raw) == 0 || len(raw) > 65536 {
		return false
	}
	packets := strings.Split(string(raw), "\x1e")
	if len(packets) > 16 {
		return false
	}
	for i, m := range packets {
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
	body := strings.Join(packets, "\x1e")
	r.Body = io.NopCloser(strings.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	return true
}
