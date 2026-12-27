package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const workerTestOrigin = "https://hhc-ai-api.internal.test.region.azurecontainerapps.io"

type splitFixture struct {
	*agentFixture
	db database
}

func setupSplit(t *testing.T) splitFixture {
	a := agentSetup(t)
	db := testDB(t)
	db.SetMaxOpenConns(4)
	token := strings.Repeat("a", 43)
	api := &service{routes: map[string]route{"webui": {token: token}}, ledger: db}
	client := &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != workerTestOrigin+workerAPI || len(r.Header) != 2 || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected worker API request")
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	a.g.desk = &desk{master: []byte(strings.Repeat("m", 32)), ai: workerTestOrigin, token: token, client: client}
	a.g.worker = &workerQueue{token: strings.Repeat("t", 43)}
	return splitFixture{a, db}
}

func splitRequest(path, cookie, body string) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Host = "ai.alive.org.tw"
	r.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: sid, Value: cookie})
		r.Header.Set("Origin", uiOrigin)
		r.Header.Set("X-Document-Session", tabID(r))
	} else {
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 43))
	}
	return r
}

func (a splitFixture) request(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.g.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "private, no-store" {
		a.t.Error("cacheable response")
	}
	return w
}

func (a splitFixture) post(path, cookie, body string, status int) string {
	a.t.Helper()
	w := a.request(splitRequest(path, cookie, body))
	if w.Code != status || (status == 200 && w.Header().Get("Content-Type") != "application/json") || (status == 204 && w.Body.Len() != 0) {
		a.t.Fatalf("%s got %d want %d", path, w.Code, status)
	}
	return w.Body.String()
}

func (a splitFixture) proposal() string {
	a.t.Helper()
	source := strings.Repeat("a", 64)
	raw := a.post("/hhc/split", "one", `{"action":"preview","sourceId":"`+source+`"}`, 200)
	var p struct {
		Tool, SourceID, Ticket string
		Until                  int64
	}
	if json.Unmarshal([]byte(raw), &p) != nil || p.Tool != splitTool || p.SourceID != source ||
		!ownerPrefix.MatchString(p.Ticket) || p.Until <= time.Now().Unix() || p.Until > time.Now().Unix()+120 {
		a.t.Fatal("invalid preview")
	}
	return fmt.Sprintf(`{"action":"confirm","sourceId":%q,"ticket":%q,"until":%d}`, p.SourceID, p.Ticket, p.Until)
}

func (a splitFixture) enqueue() string {
	a.t.Helper()
	body := a.proposal()
	first := a.post("/hhc/split", "one", body, 200)
	if a.post("/hhc/split", "one", body, 200) != first {
		a.t.Fatal("confirmation replay enqueued twice")
	}
	var res map[string]string
	if json.Unmarshal([]byte(first), &res) != nil || len(res) != 1 {
		a.t.Fatal("confirmation reply")
	}
	id, err := uuid.Parse(res["jobId"])
	if err != nil || id.Version() != 4 || id.String() != res["jobId"] {
		a.t.Fatal("job ID")
	}
	return id.String()
}

func (a splitFixture) report(id, state string, count, status int) {
	a.t.Helper()
	a.post(workerPath+"report", "", fmt.Sprintf(`{"jobId":%q,"state":%q,"count":%d}`, id, state, count), status)
}

func (a splitFixture) change(edit func(*splitJob)) {
	a.t.Helper()
	var j splitJob
	if err := j.scan(a.db.QueryRow("SELECT " + workerColumns + " FROM ai_worker_job")); err != nil {
		a.t.Fatal(err)
	}
	edit(&j)
	if _, err := a.db.Exec("UPDATE ai_worker_job SET actor=$1,created_at=$2,started_at=$3,updated_at=$4 WHERE job_id=$5", j.Actor, j.Created, j.Started, j.Updated, j.ID); err != nil {
		a.t.Fatal(err)
	}
}

func TestWorkerPanelAdmission(t *testing.T) {
	a := setupSplit(t)
	body := a.proposal()
	a.post("/hhc/split", "two", body, 403)
	a.post("/hhc/split", "one", strings.Replace(body, strings.Repeat("a", 64), strings.Repeat("b", 64), 1), 403)
	a.post("/hhc/split", "one", strings.Replace(body, `"confirm"`, `"confirm","path":"other"`, 1), 403)
	tab := tabID(splitRequest("/hhc/split", "one", body))
	source := strings.Repeat("a", 64)
	for _, until := range []int64{time.Now().Unix() - 1, time.Now().Unix() + 300} {
		forged := fmt.Sprintf(`{"action":"confirm","sourceId":%q,"ticket":%q,"until":%d}`, source, a.g.splitTicket(tab, source, until), until)
		a.post("/hhc/split", "one", forged, 403)
	}
	for _, h := range []string{"Origin", "X-Document-Session"} {
		r := splitRequest("/hhc/split", "one", body)
		r.Header.Add(h, r.Header.Get(h))
		if a.request(r).Code != 403 {
			t.Fatal("ambiguous browser binding", h)
		}
		r.Header.Del(h)
		if a.request(r).Code != 403 {
			t.Fatal("missing browser binding", h)
		}
	}
	if a.post("/hhc/split", "one", `{"action":"list"}`, 200) != "[]\n" {
		t.Fatal("unconfirmed work")
	}
	a.role = "user"
	a.permissions = []string{"ai:webui:admin", "ai:webui:use", "*"}
	a.post("/hhc/split", "one", body, 403)
	staff := a.g.sessions["two"]
	staff.role = "user"
	a.g.sessions["two"] = staff
	a.post("/hhc/check", "two", "{}", 200)
	a.post("/hhc/split", "two", `{"action":"list"}`, 403)
}

func TestWorkerRequiresDistinctCredentialAndPrivateAPI(t *testing.T) {
	g := &accessGate{secret: strings.Repeat("s", 43)}
	t.Setenv("HHC_WORKER_TOKEN", "")
	if g.initWorker() != nil || g.worker != nil {
		t.Fatal("worker enabled by default")
	}
	t.Setenv("HHC_WORKER_TOKEN", strings.Repeat("w", 43))
	if g.initWorker() == nil {
		t.Fatal("missing private API")
	}
	g.desk = &desk{token: strings.Repeat("a", 43), ai: workerTestOrigin}
	for _, secret := range []string{"short", strings.Repeat("/", 43), g.secret, g.desk.token} {
		t.Setenv("HHC_WORKER_TOKEN", secret)
		if g.initWorker() == nil || g.worker != nil {
			t.Fatal("unsafe worker credential")
		}
	}
	t.Setenv("HHC_WORKER_TOKEN", strings.Repeat("w", 43))
	if g.initWorker() != nil || g.worker == nil {
		t.Fatal("configured worker unavailable")
	}
}

func TestWorkerDeviceBoundary(t *testing.T) {
	a := setupSplit(t)
	for _, h := range []string{"Authorization", "Origin", "Cookie", "X-Document-Session"} {
		r := splitRequest(workerPath+"claim", "", "{}")
		r.Header.Add(h, "untrusted")
		if a.request(r).Code != 403 {
			t.Fatal("accepted untrusted header", h)
		}
	}
	for _, auth := range []string{"", "Bearer bad"} {
		r := splitRequest(workerPath+"claim", "", "{}")
		r.Header.Set("Authorization", auth)
		if a.request(r).Code != 403 {
			t.Fatal("accepted invalid worker token")
		}
	}
	for _, bad := range []string{"null", "[]", strings.Repeat(" ", 1024) + "{}", `{"path":"x"}`, `{}{}`} {
		a.post(workerPath+"claim", "", bad, 400)
	}
	a.post(workerPath+"claim?x", "", "{}", 400)
	a.post(workerPath+"claim", "one", "{}", 403)
	a.post(workerPath+"report", "", `{"state":"running","state":"completed","jobId":"x","count":1}`, 400)
	a.g.worker = nil
	a.post(workerPath+"claim", "", "{}", 403)
	a.post("/hhc/split", "one", `{"action":"list"}`, 403)
}

func TestWorkerContractAndReplay(t *testing.T) {
	a := setupSplit(t)
	id := a.enqueue()
	a.report(id, "running", 0, 409)
	now := time.Now().Unix()
	raw := a.post(workerPath+"claim", "", "{}", 200)
	var claim map[string]any
	if json.Unmarshal([]byte(raw), &claim) != nil || len(claim) != 4 ||
		claim["jobId"] != id || claim["tool"] != "split-sunday-video-to-mp3" || claim["sourceId"] != strings.Repeat("a", 64) {
		t.Fatal("CLI claim contract or secret disclosure")
	}
	expires, ok := claim["expiresAt"].(float64)
	if !ok || int64(expires) < now+900 || int64(expires) > time.Now().Unix()+900 {
		t.Fatal("invalid claim lifetime")
	}
	a.post(workerPath+"claim", "", "{}", 204)
	a.report("invalid", "running", 0, 400)
	a.report(uuid.NewString(), "running", 0, 404)
	a.report(id, "completed", 1, 409)
	a.report(id, "running", 1, 400)
	a.report(id, "not-a-state", 0, 400)
	a.report(id, "failed", 1, 400)
	a.report(id, "completed", 201, 400)
	a.report(id, "completed", 0, 400)
	a.report(id, "running", 0, 204)
	a.report(id, "running", 0, 204)
	a.report(id, "completed", 2, 204)
	a.report(id, "completed", 2, 204)
	a.report(id, "completed", 3, 409)
	a.report(id, "failed", 0, 409)
	a.report(id, "running", 0, 409)
	raw = a.post("/hhc/split", "two", `{"action":"list"}`, 200)
	var jobs []splitJob
	if json.Unmarshal([]byte(raw), &jobs) != nil || len(jobs) != 1 || jobs[0].ID != id || jobs[0].State != "completed" || jobs[0].Count != 2 ||
		strings.Contains(raw, `"actor"`) || strings.Contains(raw, `"session"`) {
		t.Fatal("private status projection")
	}
	a.change(func(j *splitJob) { j.Actor = a.g.workerActor(accessSession{user: uuid.NewString() + "@staff.invalid"}) })
	if a.post("/hhc/split", "two", `{"action":"list"}`, 200) != "[]\n" {
		t.Fatal("exposed another admin's job")
	}
	a.post("/hhc/split", "one", a.proposal(), 409)
}

func TestWorkerAuthorizationBoundaries(t *testing.T) {
	t.Run("revoked before claim", func(t *testing.T) {
		a := setupSplit(t)
		a.enqueue()
		a.role = "user"
		a.post(workerPath+"claim", "", "{}", 204)
	})
	t.Run("revoked before first running", func(t *testing.T) {
		a := setupSplit(t)
		id := a.enqueue()
		a.post(workerPath+"claim", "", "{}", 200)
		a.role = "user"
		a.report(id, "running", 0, 403)
		a.report(id, "completed", 1, 409)
		a.report(id, "unknown", 0, 204)
		a.report(id, "completed", 1, 409)
		a.role = "admin"
		if id == a.enqueue() {
			t.Fatal("revoked pre-start claim blocked a new confirmation")
		}
	})
	t.Run("local processing outlives tab", func(t *testing.T) {
		a := setupSplit(t)
		id := a.enqueue()
		a.post(workerPath+"claim", "", "{}", 200)
		a.report(id, "running", 0, 204)
		delete(a.g.sessions, "one")
		a.report(id, "running", 0, 204)
		a.report(id, "completed", 1, 204)
		a.post("/hhc/split", "one", `{"action":"list"}`, 403)
	})
}

func TestWorkerExpiry(t *testing.T) {
	t.Run("queued", func(t *testing.T) {
		a := setupSplit(t)
		id := a.enqueue()
		a.change(func(j *splitJob) { j.Created -= 120; j.Updated = j.Created })
		a.post(workerPath+"claim", "", "{}", 204)
		if !strings.Contains(a.post("/hhc/split", "one", `{"action":"list"}`, 200), `"state":"expired"`) {
			t.Fatal("did not expire queued job")
		}
		if id == a.enqueue() {
			t.Fatal("reused expired ID")
		}
	})
	t.Run("claimed but not started", func(t *testing.T) {
		a := setupSplit(t)
		id := a.enqueue()
		a.post(workerPath+"claim", "", "{}", 200)
		a.change(func(j *splitJob) { j.Updated -= 120; j.Created = j.Updated })
		a.report(id, "running", 0, 409)
		a.report(id, "completed", 1, 409)
		if id == a.enqueue() {
			t.Fatal("lost claim blocked a new confirmation")
		}
		a.report(id, "unknown", 0, 204)
		a.report(id, "running", 0, 409)
	})
	for _, timeout := range []string{"stale heartbeat", "four hours"} {
		t.Run(timeout, func(t *testing.T) {
			a := setupSplit(t)
			id := a.enqueue()
			a.post(workerPath+"claim", "", "{}", 200)
			a.report(id, "running", 0, 204)
			a.change(func(j *splitJob) {
				if timeout == "stale heartbeat" {
					j.Updated -= 120
					j.Started = j.Updated
				} else {
					j.Started -= 4 * 3600
				}
				j.Created = j.Started
			})
			if !strings.Contains(a.post("/hhc/split", "one", `{"action":"list"}`, 200), `"state":"unknown"`) {
				t.Fatal("unknown state missing")
			}
			a.change(func(j *splitJob) { j.Created -= 31 * 86400 })
			if id != a.enqueue() || !strings.Contains(a.post("/hhc/split", "one", `{"action":"list"}`, 200), id) {
				t.Fatal("unresolved execution lost its status or was retried")
			}
			a.report(id, "running", 0, 409)
			a.report(id, "completed", 1, 204)
			a.report(id, "completed", 1, 204)
		})
	}
}

func TestWorkerOnlyOneConcurrentClaim(t *testing.T) {
	a := setupSplit(t)
	a.enqueue()
	codes := make(chan int, 8)
	for range cap(codes) {
		go func() { codes <- a.request(splitRequest(workerPath+"claim", "", "{}")).Code }()
	}
	claimed := 0
	for range cap(codes) {
		switch code := <-codes; code {
		case 200:
			claimed++
		case 204, 409:
		default:
			t.Errorf("unexpected claim result %d", code)
		}
	}
	if claimed != 1 {
		t.Fatalf("claimed %d times", claimed)
	}
}
