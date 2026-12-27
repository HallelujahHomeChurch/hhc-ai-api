package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// The single account replica coalesces identical reads. There is no durable
// queue, address or control payload. Restarting discards pending observations.
type projectorCheck struct {
	mu                           sync.Mutex
	nonce                        string
	requested, claimed, received time.Time
	left, center                 string
}

const (
	probeHeader  = "X-Projector-Probe"
	offerWindow  = 70 * time.Second
	reportWindow = 20 * time.Second
)

func (p *projectorCheck) expired(now time.Time) bool {
	if p.claimed.IsZero() {
		return now.Sub(p.requested) >= offerWindow
	}
	return now.Sub(p.claimed) >= reportWindow
}

func (p *projectorCheck) panel(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 1 || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Authorization")) != 0 {
		denyUI(w)
		return
	}
	d, ok := workerBody(r)
	action := workerString(d, "action")
	if !ok || len(d) != 1 || (action != "refresh" && action != "status") {
		w.WriteHeader(400)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if !p.received.IsZero() && now.Sub(p.received) < 30*time.Second {
		workerJSON(w, map[string]any{"state": "ready", "observed": p.received.Unix(), "l200": p.left, "l635": p.center})
		return
	}
	if p.nonce == "" || p.expired(now) {
		if action != "refresh" {
			workerJSON(w, map[string]string{"state": "expired"})
			return
		}
		p.nonce = opaque()
		p.requested = now
		p.claimed = time.Time{}
		p.received = time.Time{}
	}
	workerJSON(w, map[string]string{"state": "waiting"})
}

// Only idle audio polls receive a one-shot challenge. Old workers ignore it.
func (p *projectorCheck) offer(w http.ResponseWriter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nonce != "" && p.claimed.IsZero() && !p.expired(time.Now()) {
		p.claimed = time.Now()
		w.Header().Set(probeHeader, p.nonce)
	}
}

func powerState(v string) bool {
	switch v {
	case "standby", "on", "cooling", "warming", "unavailable", "mismatch", "auth":
		return true
	}
	return false
}

func (p *projectorCheck) report(w http.ResponseWriter, d map[string]json.RawMessage) {
	a, b := workerString(d, "l200"), workerString(d, "l635")
	if len(d) != 3 || !powerState(a) || !powerState(b) {
		w.WriteHeader(400)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nonce == "" || workerString(d, "probe") != p.nonce || p.claimed.IsZero() || p.expired(time.Now()) {
		w.WriteHeader(409)
		return
	}
	p.nonce = ""
	p.received = time.Now()
	p.left, p.center = a, b
	w.WriteHeader(204)
}
