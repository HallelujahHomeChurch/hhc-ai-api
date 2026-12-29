package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"
)

const workerPath = "/hhc/worker/v1/"
const splitTool = "split-sunday-video-to-mp3"

type workerQueue struct {
	token string
	print *workerPrinter
}
type splitJob struct {
	ID         string `json:"jobId"`
	Source     string `json:"sourceId"`
	State      string `json:"state"`
	Count      int    `json:"count"`
	Created    int64  `json:"created"`
	Started    int64  `json:"started"`
	Updated    int64  `json:"updated"`
	PrintUntil int64  `json:"printUntil,omitempty"`
	Actor      string `json:"actor,omitempty"`
	Session    string `json:"session,omitempty"`
}

func (g *accessGate) initWorker() error {
	secret := os.Getenv("HHC_WORKER_TOKEN")
	if secret == "" {
		return nil
	}
	if g.desk == nil || !regexp.MustCompile("^[A-Za-z0-9_-]{43}$").MatchString(secret) || secret == g.desk.token || secret == g.secret {
		return ErrUnavailable
	}
	if !chatOrigin.MatchString(g.desk.ai) || !validToken.MatchString(g.desk.token) {
		return ErrUnavailable
	}
	g.worker = &workerQueue{token: secret}
	return nil
}

func workerBody(r *http.Request) (map[string]json.RawMessage, bool) {
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || len(r.Header.Values("Content-Encoding")) != 0 || r.URL.ForceQuery || r.URL.RawQuery != "" {
		return nil, false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 1025))
	var data map[string]json.RawMessage
	if e != nil || len(raw) > 1024 || json.Unmarshal(raw, &data) != nil || data == nil || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return nil, false
	}
	return data, true
}
func workerString(d map[string]json.RawMessage, key string) string {
	var v string
	if json.Unmarshal(d[key], &v) != nil {
		return ""
	}
	return v
}
func workerJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func (j splitJob) active() bool {
	return j.State == "queued" || j.State == "claimed" || j.State == "running"
}
func (d *desk) workerCall(ctx context.Context, c workerCommand) workerReply {
	var reply workerReply
	if d.post(ctx, d.ai+workerAPI, c, &reply) != nil {
		return workerReply{Status: 503}
	}
	switch reply.Status {
	case 200, 204, 403, 404, 409, 429:
		return reply
	}
	return workerReply{Status: 503}
}

func (g *accessGate) workerActor(v accessSession) string {
	return hex.EncodeToString(g.desk.key(v.user, "worker-owner"))
}

// Claim and first running require the submitting admin session. Later heartbeats only record local progress.
func (g *accessGate) workerAdmin(ctx context.Context, j splitJob) bool {
	var v accessSession
	var key string
	g.mu.Lock()
	for k, s := range g.sessions {
		if s.role != "admin" {
			continue
		}
		hash := sha256.Sum256([]byte("desk:" + k))
		if hex.EncodeToString(hash[:]) == j.Session {
			key = k
			v = s
			break
		}
	}
	g.mu.Unlock()
	if key == "" {
		return g.workerOIDCAdmin(ctx, j)
	}
	if g.workerActor(v) != j.Actor {
		return false
	}
	r := &http.Request{Header: make(http.Header)}
	r.AddCookie(&http.Cookie{Name: sid, Value: key})
	return g.isCurrentAdmin(ctx, r, v)
}

func (g *accessGate) workerDevice(w http.ResponseWriter, r *http.Request) {
	q := g.worker
	if q == nil || r.Method != "POST" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+q.token)) != 1 || len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Cookie")) != 0 || len(r.Header.Values("X-Document-Session")) != 0 {
		denyUI(w)
		return
	}
	d, ok := workerBody(r)
	claim := r.URL.Path == workerPath+"claim"
	binding := workerString(d, "print")
	printing := ownerPrefix.MatchString(binding)
	if !ok || (claim && len(d) != 0 && !(printing && len(d) == 1)) ||
		(!claim && (r.URL.Path != workerPath+"report" || len(d) != 3 && !(printing && len(d) == 4 && workerString(d, "state") == "running"))) {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	c := workerCommand{Action: "claim"}
	if !claim {
		count, err := strconv.Atoi(string(d["count"]))
		c = workerCommand{Action: "report", ID: workerString(d, "jobId"), State: workerString(d, "state"), Count: count}
		if err != nil || !validReport(c.State, count) || c.ID == "" {
			w.WriteHeader(400)
			return
		}
	}
	if claim || c.State == "running" {
		lookup := workerCommand{Action: "lookup", ID: c.ID}
		if claim {
			lookup.Action = "pending"
		}
		if !lookup.valid() {
			w.WriteHeader(400)
			return
		}
		result := g.desk.workerCall(ctx, lookup)
		if result.Status != 200 {
			w.WriteHeader(result.Status)
			return
		}
		j := result.Job
		if !claim && (j.ID != c.ID || (j.State != "claimed" && j.State != "running")) {
			w.WriteHeader(409)
			return
		}
		if j.PrintUntil != 0 {
			g.printDevice(ctx, w, j, claim, binding)
			return
		}
		if !claim && printing {
			w.WriteHeader(400)
			return
		}
		if (claim || j.State == "claimed") && !g.workerAdmin(ctx, j) {
			if claim {
				w.WriteHeader(204)
			} else {
				denyUI(w)
			}
			return
		}
		c.ID, c.Actor, c.Session = j.ID, j.Actor, j.Session
	}
	if !c.valid() {
		w.WriteHeader(400)
		return
	}
	result := g.desk.workerCall(ctx, c)
	if claim && result.Status == 200 {
		j := result.Job
		workerJSON(w, map[string]any{"jobId": j.ID, "tool": splitTool, "sourceId": j.Source, "expiresAt": j.Updated + 900})
		return
	}
	w.WriteHeader(result.Status)
}

func (g *accessGate) splitTicket(tab, source string, until int64) string {
	mac := hmac.New(sha256.New, g.desk.key(tab, "worker-confirm"))
	mac.Write([]byte(splitTool + "|" + source + "|" + strconv.FormatInt(until, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (g *accessGate) splitPanel(w http.ResponseWriter, r *http.Request, v accessSession) {
	q := g.worker
	if q == nil || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Origin")) != 1 || !g.isCurrentAdmin(r.Context(), r, v) {
		denyUI(w)
		return
	}
	d, ok := workerBody(r)
	if !ok {
		w.WriteHeader(400)
		return
	}
	now := time.Now().Unix()
	action, source := workerString(d, "action"), workerString(d, "sourceId")
	tab := tabID(r)
	if action == "preview" && len(d) == 2 && ownerPrefix.MatchString(source) {
		workerJSON(w, map[string]any{"tool": splitTool, "sourceId": source, "ticket": g.splitTicket(tab, source, now+120), "until": now + 120})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	actor := g.workerActor(v)
	if action == "list" && len(d) == 1 {
		result := g.desk.workerCall(ctx, workerCommand{Action: "list", Actor: actor})
		if !g.isCurrentAdmin(ctx, r, v) {
			denyUI(w)
			return
		}
		if result.Status != 200 {
			w.WriteHeader(result.Status)
			return
		}
		for i := range result.Jobs {
			result.Jobs[i].Actor, result.Jobs[i].Session = "", ""
		}
		workerJSON(w, result.Jobs)
		return
	}
	until, err := strconv.ParseInt(string(d["until"]), 10, 64)
	if action != "confirm" || len(d) != 4 || !ownerPrefix.MatchString(source) || err != nil || until <= time.Now().Unix() || until > now+120 || !hmac.Equal([]byte(workerString(d, "ticket")), []byte(g.splitTicket(tab, source, until))) {
		denyUI(w)
		return
	}
	if !g.isCurrentAdmin(ctx, r, v) {
		denyUI(w)
		return
	}
	result := g.desk.workerCall(ctx, workerCommand{Action: "submit", Actor: actor, Session: tab, Source: source, Until: until})
	if result.Status != 200 {
		w.WriteHeader(result.Status)
		return
	}
	workerJSON(w, map[string]string{"jobId": result.Job.ID})
}
