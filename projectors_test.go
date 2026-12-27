package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const panelPath = "/hhc/projectors"
const refreshProbe = `{"action":"refresh"}`
const pollProbe = `{"action":"status"}`

func TestProjectorAccess(t *testing.T) {
	a := setupSplit(t)
	a.post(panelPath, "missing", refreshProbe, 403)
	a.post(panelPath, "", refreshProbe, 403)
	for _, h := range []string{"Origin", "X-Document-Session", "Authorization"} {
		r := splitRequest(panelPath, "one", refreshProbe)
		r.Header.Add(h, "other")
		if a.request(r).Code != 403 {
			t.Fatal("unexpected binding", h)
		}
	}
	for _, bad := range []string{`{"action":"power"}`, `{"action":"refresh","ip":"other"}`,
		`{"action":"refresh","action":"status"}`, `{"action":null}`, strings.Repeat(" ", 1024) + refreshProbe} {
		a.post(panelPath, "one", bad, 400)
	}
	if a.g.worker.projectors.nonce != "" {
		t.Fatal("invalid request scheduled a read")
	}
	a.role, a.permissions = "user", []string{"ai:webui:use"}
	staff := a.g.sessions["two"]
	staff.role = "user"
	a.g.sessions["two"] = staff
	a.post(panelPath, "two", refreshProbe, 200)
	a.post("/hhc/split", "two", `{"action":"list"}`, 403)
	a.post(workerPath+"report", "two", "{}", 403)
	a.permissions = []string{"*", "ai:webui:admin"}
	a.post(panelPath, "two", pollProbe, 403)
	a.role = "admin"
	a.g.worker = nil
	a.post(panelPath, "one", refreshProbe, 403)
}

func TestProjectorIdleClaimAndReplay(t *testing.T) {
	a := setupSplit(t)
	p := &a.g.worker.projectors
	claim := func() string {
		w := a.request(splitRequest(workerPath+"claim", "", "{}"))
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatal("changed idle contract")
		}
		return w.Header().Get(probeHeader)
	}
	report := func(nonce string) string {
		return fmt.Sprintf(`{"probe":%q,"l200":"standby","l635":"mismatch"}`, nonce)
	}
	check := func(action, state string) {
		t.Helper()
		if a.post(panelPath, "one", action, 200) != fmt.Sprintf("{\"state\":%q}\n", state) {
			t.Fatal("unexpected state", state)
		}
	}
	check(pollProbe, "expired")
	if claim() != "" {
		t.Fatal("poll triggered a probe")
	}
	check(refreshProbe, "waiting")
	first := p.nonce
	check(refreshProbe, "waiting")
	a.post(workerPath+"report", "", report(first), 409)
	if len(first) != 43 || claim() != first || claim() != "" {
		t.Fatal("probe must be issued only once")
	}
	a.post(workerPath+"report", "", report("invalid"), 409)
	a.post(workerPath+"report", "", strings.Replace(report(first), "standby", "other", 1), 400)
	a.post(workerPath+"report", "", report(first), 204)
	a.post(workerPath+"report", "", report(first), 409)
	raw := a.post(panelPath, "two", pollProbe, 200)
	var data map[string]any
	if json.Unmarshal([]byte(raw), &data) != nil || len(data) != 4 || data["observed"] != float64(p.received.Unix()) ||
		data["state"] != "ready" || data["l200"] != "standby" || data["l635"] != "mismatch" ||
		raw != a.post(panelPath, "one", refreshProbe, 200) || claim() != "" {
		t.Fatal("unexpected cached projection")
	}
	p.received = time.Now().Add(-31 * time.Second)
	check(pollProbe, "expired")
	check(refreshProbe, "waiting")
	p.requested = time.Now().Add(-offerWindow)
	if claim() != "" {
		t.Fatal("late offer")
	}
	check(pollProbe, "expired")
	check(refreshProbe, "waiting")
	next := claim()
	if next == "" || next == first {
		t.Fatal("missing fresh nonce")
	}
	a.post(workerPath+"report", "", report(first), 409)
	p.claimed = time.Now().Add(-reportWindow)
	a.post(workerPath+"report", "", report(next), 409)
	check(pollProbe, "expired")
}

func TestProjectorDoesNotDisplaceAudio(t *testing.T) {
	a := setupSplit(t)
	id := a.enqueue()
	a.post(panelPath, "one", refreshProbe, 200)
	w := a.request(splitRequest(workerPath+"claim", "", "{}"))
	if w.Code != 200 || w.Header().Get(probeHeader) != "" || !strings.Contains(w.Body.String(), id) {
		t.Fatal("audio claim changed")
	}
}
