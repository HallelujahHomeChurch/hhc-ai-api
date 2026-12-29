package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWorkerPrivateAPI(t *testing.T) {
	a := setupSplit(t)
	token := a.g.desk.token
	s := service{ledger: a.db, routes: map[string]route{"webui": {token: token}, "line": {token: "line"}}}
	b, _ := json.Marshal(workerCommand{Action: "pending"})
	for _, tc := range []struct {
		auth, path, header, body string
		code                     int
	}{
		{"line", workerAPI, "", string(b), 403},
		{"cms", workerAPI, "", string(b), 403},
		{a.g.worker.token, workerAPI, "", string(b), 403},
		{token, workerAPI + "?x", "", string(b), 404},
		{token, workerAPI, "Origin", string(b), 400},
		{token, workerAPI, "Cookie", string(b), 400},
		{token, workerAPI, "X-HHC-AI-Actor", string(b), 400},
		{token, workerAPI, "", strings.Replace(string(b), "{", `{"Action":"list",`, 1), 400},
		{token, workerAPI, "", strings.Replace(string(b), "{", `{"path":"x",`, 1), 400},
		{token, workerAPI, "", strings.Replace(string(b), "pending", "submit", 1), 400},
		{token, workerAPI, "", string(b), 200},
	} {
		r := splitRequest(tc.path, "", tc.body)
		r.Header.Set("Authorization", "Bearer "+tc.auth)
		if tc.header != "" {
			r.Header.Set(tc.header, "x")
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("X-AI-Outcome") != "unbilled" {
			t.Errorf("worker API got %d want %d", w.Code, tc.code)
		}
	}
}

func TestWorkerReplicas(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	c := workerCommand{Action: "submit", Actor: strings.Repeat("a", 64), Session: strings.Repeat("b", 64), Source: strings.Repeat("c", 64), Until: time.Now().Unix() + 120}
	race := func(c workerCommand) string {
		replies := make(chan workerReply, 16)
		for range cap(replies) {
			go func() {
				r, err := db.worker(t.Context(), c)
				if err != nil {
					t.Error(err)
				}
				replies <- r
			}()
		}
		id := ""
		success := 0
		for range cap(replies) {
			r := <-replies
			if r.Status == 200 {
				if id != "" && id != r.Job.ID {
					t.Error("duplicate execution")
				}
				id = r.Job.ID
				success++
			} else if r.Status != 409 {
				t.Error("unexpected status", r.Status)
			}
		}
		if c.Action == "submit" && success != cap(replies) || c.Action == "claim" && success != 1 {
			t.Error("unexpected success count", success)
		}
		return id
	}
	id := race(c)
	other := c
	other.Actor = strings.Repeat("d", 64)
	if r, e := db.worker(t.Context(), other); e != nil || r.Status != 409 || r.Job.ID != "" {
		t.Fatal("foreign receipt", e)
	}
	if r, e := db.worker(t.Context(), workerCommand{Action: "list", Actor: other.Actor}); e != nil || r.Status != 200 || len(r.Jobs) != 0 {
		t.Fatal("foreign list", e)
	}
	other.Source = strings.Repeat("d", 64)
	if r, e := db.worker(t.Context(), other); e != nil || r.Status != 409 {
		t.Fatal("second active job", e)
	}
	claim := workerCommand{Action: "claim", ID: id, Actor: c.Actor, Session: other.Source}
	if r, e := db.worker(t.Context(), claim); e != nil || r.Status != 409 {
		t.Fatal("session mismatch", e)
	}
	claim.Session = c.Session
	race(claim)
	if _, err := db.Exec("UPDATE ai_worker_job SET state='completed',file_count=1"); err == nil {
		t.Fatal("completion without start")
	}
	if _, err := db.Exec("UPDATE ai_worker_job SET state='expired',created_at=1"); err != nil {
		t.Fatal(err)
	}
	if r, e := db.worker(t.Context(), c); e != nil || r.Job.ID == id || r.Status != 200 {
		t.Fatal("retention", e)
	}
	var total int
	if db.QueryRow("SELECT count(*) FROM ai_worker_job").Scan(&total) != nil || total != 1 {
		t.Fatal("receipt retained")
	}
}

func TestWorkerLockIsolation(t *testing.T) {
	db := testDB(t)
	db.SetMaxOpenConns(4)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock(hashtext('hhc-ai-worker'),1)"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := db.worker(ctx, workerCommand{Action: "pending"}); done <- err }()
	if _, err = db.ExecContext(t.Context(), "INSERT INTO ai_budget(period,provider) VALUES(current_date,'openai')"); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err == nil || ctx.Err() == nil {
		t.Fatal("worker lock did not time out")
	}
}

func TestWorkerRuntimePrivileges(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	db.SetMaxOpenConns(1)
	if db.workerReady(ctx) {
		t.Fatal("accepted database owner")
	}
	var name string
	if err := db.QueryRow("SELECT current_schema()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	role := "runtime_" + name
	if _, err := db.Exec("CREATE ROLE " + role + " NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec("RESET ROLE; DROP OWNED BY " + role + "; DROP ROLE " + role); err != nil {
			t.Error(err)
		}
	}()
	grant := func(sql string) {
		t.Helper()
		if _, err := db.Exec("RESET ROLE; " + sql + "; SET ROLE " + role); err != nil {
			t.Fatal(err)
		}
	}
	grant("GRANT USAGE ON SCHEMA " + name + " TO " + role + "; GRANT SELECT,INSERT,UPDATE ON ai_budget,ai_attempt TO " + role)
	if db.workerReady(ctx) {
		t.Fatal("accepted missing worker grants")
	}
	grant("GRANT SELECT,INSERT,UPDATE,DELETE ON ai_worker_job TO " + role)
	if !db.workerReady(ctx) {
		t.Fatal("minimum runtime denied")
	}
	c := workerCommand{Action: "submit", Actor: strings.Repeat("a", 64), Session: strings.Repeat("b", 64), Source: strings.Repeat("c", 64), Until: time.Now().Unix() + 120}
	if r, err := db.worker(ctx, c); err != nil || r.Status != 200 {
		t.Fatal("runtime failed", err)
	}
	grant("ALTER TABLE ai_worker_job DROP COLUMN print_until")
	if db.workerReady(ctx) {
		t.Fatal("accepted missing print migration")
	}
	grant(schema)
	if !db.workerReady(ctx) {
		t.Fatal("migration not ready")
	}
	if pending, err := db.worker(ctx, workerCommand{Action: "pending"}); err != nil || pending.Status != 200 || pending.Job.PrintUntil != 0 || pending.Job.Source != c.Source {
		t.Fatal("existing audio job changed", err)
	}
	for _, sql := range []string{"DELETE FROM ai_attempt", "DELETE FROM ai_budget", "TRUNCATE ai_worker_job", "ALTER TABLE ai_worker_job DROP COLUMN actor"} {
		if _, err := db.Exec(sql); err == nil {
			t.Fatal("excess privileges", sql)
		}
	}
	grant("GRANT DELETE ON ai_attempt TO " + role)
	if db.workerReady(ctx) {
		t.Fatal("accepted ledger delete")
	}
}
