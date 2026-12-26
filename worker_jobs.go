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
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const workerPath = "/hhc/worker/v1/"
const splitTool = "split-sunday-video-to-mp3"

type workerQueue struct {
	store workerStore
	token string
}
type splitJob struct {
	ID      string `json:"jobId"`
	Source  string `json:"sourceId"`
	State   string `json:"state"`
	Count   int    `json:"count"`
	Created int64  `json:"created"`
	Started int64  `json:"started"`
	Updated int64  `json:"updated"`
	Actor   string `json:"actor,omitempty"`
	Session string `json:"session,omitempty"`
}

func (g *accessGate) initWorker() error {
	secret := os.Getenv("HHC_WORKER_TOKEN")
	if secret == "" {
		return nil
	}
	if g.desk == nil || !regexp.MustCompile("^[A-Za-z0-9_-]{43}$").MatchString(secret) || secret == g.desk.token || secret == g.secret {
		return ErrUnavailable
	}
	store, ok := g.desk.store.(blobStore)
	if !ok {
		return ErrUnavailable
	}
	g.worker = &workerQueue{store: newWorkerStore(store), token: secret}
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
func (q *workerQueue) load(ctx context.Context, now int64) ([]splitJob, string, error) {
	raw, etag, e := q.store.load(ctx)
	if e != nil {
		return nil, "", e
	}
	jobs := []splitJob{}
	if etag != "" && (json.Unmarshal(raw, &jobs) != nil || jobs == nil) {
		return nil, "", ErrUnavailable
	}
	for i := range jobs {
		j := &jobs[i]
		// A lost claim cannot have started work without a committed running ACK.
		if (j.State == "queued" && now-j.Created >= 120) || (j.State == "claimed" && now-j.Updated >= 120) {
			j.State = "expired"
		}
		if j.State == "running" && (now-j.Updated >= 120 || (j.Started != 0 && now-j.Started >= 4*3600)) {
			j.State = "unknown"
		}
	}
	return jobs, etag, nil
}
func (q *workerQueue) save(ctx context.Context, jobs []splitJob, etag string) bool {
	raw, err := json.Marshal(jobs)
	return err == nil && q.store.save(ctx, raw, etag) == nil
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
	if key == "" || g.workerActor(v) != j.Actor {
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
	if !ok || (claim && len(d) != 0) || (!claim && (r.URL.Path != workerPath+"report" || len(d) != 3)) {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	now := time.Now().Unix()
	jobs, etag, err := q.load(ctx, now)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if claim {
		for i := range jobs {
			j := &jobs[i]
			if j.State != "queued" {
				continue
			}
			if !g.workerAdmin(ctx, *j) || time.Now().Unix()-j.Created >= 120 {
				w.WriteHeader(204)
				return
			}
			j.State, j.Updated = "claimed", now
			if !q.save(ctx, jobs, etag) {
				w.WriteHeader(409)
				return
			}
			workerJSON(w, map[string]any{"jobId": j.ID, "tool": splitTool, "sourceId": j.Source, "expiresAt": now + 900})
			return
		}
		w.WriteHeader(204)
		return
	}
	id, state := workerString(d, "jobId"), workerString(d, "state")
	count, err := strconv.Atoi(string(d["count"]))
	if err != nil || !slices.Contains([]string{"running", "completed", "failed", "unknown"}, state) || (state == "completed" && (count < 1 || count > 200)) || (state != "completed" && count != 0) {
		w.WriteHeader(400)
		return
	}
	for i := range jobs {
		j := &jobs[i]
		if j.ID != id {
			continue
		}
		if !j.active() {
			if (j.State == state && j.Count == count) || (j.State == "expired" && state == "unknown") {
				w.WriteHeader(204)
				return
			}
			if j.State != "unknown" || state == "running" {
				w.WriteHeader(409)
				return
			}
			// A delayed terminal receipt can resolve an expired heartbeat, but it
			// cannot authorize further execution or overwrite a known outcome.
		}
		if j.State == "queued" || (state == "completed" && j.Started == 0) {
			w.WriteHeader(409)
			return
		}
		if state == "running" && j.State == "claimed" {
			if !g.workerAdmin(ctx, *j) {
				denyUI(w)
				return
			}
			if time.Now().Unix()-j.Updated >= 120 {
				w.WriteHeader(409)
				return
			}
			j.Started = now
		}
		if j.State == "claimed" && state == "unknown" {
			state = "expired"
		}
		j.State, j.Count, j.Updated = state, count, now
		if !q.save(ctx, jobs, etag) {
			w.WriteHeader(409)
			return
		}
		w.WriteHeader(204)
		return
	}
	w.WriteHeader(404)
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
	jobs, etag, e := q.load(ctx, now)
	if e != nil {
		w.WriteHeader(503)
		return
	}
	if !g.isCurrentAdmin(ctx, r, v) {
		denyUI(w)
		return
	}
	if action == "list" && len(d) == 1 {
		out := []splitJob{}
		for _, j := range jobs {
			if j.Actor == actor && (now-j.Created < 30*86400 || j.State == "unknown") {
				j.Actor, j.Session = "", ""
				out = append(out, j)
			}
		}
		slices.Reverse(out)
		workerJSON(w, out)
		return
	}
	until, err := strconv.ParseInt(string(d["until"]), 10, 64)
	if action != "confirm" || len(d) != 4 || !ownerPrefix.MatchString(source) || err != nil || until <= time.Now().Unix() || until > now+120 || !hmac.Equal([]byte(workerString(d, "ticket")), []byte(g.splitTicket(tab, source, until))) {
		denyUI(w)
		return
	}
	jobs = slices.DeleteFunc(jobs, func(j splitJob) bool { return now-j.Created >= 30*86400 && j.State != "unknown" })
	for _, j := range jobs {
		if j.Source == source && j.State != "expired" {
			if j.Actor == actor {
				workerJSON(w, map[string]string{"jobId": j.ID})
				return
			}
			w.WriteHeader(409)
			return
		}
		if j.active() {
			w.WriteHeader(409)
			return
		}
	}
	if len(jobs) >= 1000 {
		w.WriteHeader(429)
		return
	}
	j := splitJob{ID: uuid.NewString(), Source: source, Actor: actor, Session: tab, State: "queued", Created: now, Updated: now}
	if !q.save(ctx, append(jobs, j), etag) {
		w.WriteHeader(409)
		return
	}
	workerJSON(w, map[string]string{"jobId": j.ID})
}
