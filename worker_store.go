package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const workerAPI = uiBase + "/worker"

// Leave the rest of the existing pool available to inference and usage queries.
var workerSlot = make(chan struct{}, 1)

type workerCommand struct {
	Action, ID, Actor, Session, Source, State string
	Count                                     int
	Until                                     int64
}

type workerReply struct {
	Status int
	Job    splitJob
	Jobs   []splitJob
}

func validReport(state string, count int) bool {
	switch state {
	case "completed":
		return count >= 1 && count <= 200
	case "running", "failed", "unknown":
		return count == 0
	}
	return false
}

func (c workerCommand) valid() bool {
	want := workerCommand{Action: c.Action}
	bound := ownerPrefix.MatchString(c.Actor) && ownerPrefix.MatchString(c.Session)
	switch c.Action {
	case "list":
		if !ownerPrefix.MatchString(c.Actor) {
			return false
		}
		want.Actor = c.Actor
	case "submit", "print":
		if !bound || !ownerPrefix.MatchString(c.Source) || c.Until <= 0 {
			return false
		}
		if c.Action == "print" {
			id, err := uuid.Parse(c.ID)
			if err != nil || id.Version() != 4 || id.String() != c.ID {
				return false
			}
			want.ID = c.ID
		}
		want.Actor, want.Session, want.Source, want.Until = c.Actor, c.Session, c.Source, c.Until
	case "pending":
	case "claim", "lookup", "report":
		id, e := uuid.Parse(c.ID)
		if e != nil || id.Version() != 4 || id.String() != c.ID {
			return false
		}
		want.ID = c.ID
		if c.Action == "claim" || (c.Action == "report" && c.State == "running") {
			if !bound {
				return false
			}
			want.Actor, want.Session = c.Actor, c.Session
		}
		if c.Action == "report" {
			if !validReport(c.State, c.Count) {
				return false
			}
			want.State, want.Count = c.State, c.Count
		}
	default:
		return false
	}
	return c == want
}

func (s *service) serveWorker(w http.ResponseWriter, r *http.Request) {
	var c workerCommand
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	if err != nil || len(raw) > 1024 || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || len(r.Header.Values("Content-Encoding")) != 0 || len(r.Header.Values("Cookie")) != 0 || len(r.Header.Values("Origin")) != 0 || json.Unmarshal(raw, &c) != nil || !c.valid() {
		reject(w, 400)
		return
	}
	// Only the sidecar's canonical encoding is accepted, including exact keys.
	canonical, _ := json.Marshal(c)
	if !bytes.Equal(raw, canonical) {
		reject(w, 400)
		return
	}
	db, ok := s.ledger.(database)
	if !ok {
		reject(w, 503)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	select {
	case workerSlot <- struct{}{}:
		defer func() { <-workerSlot }()
	case <-ctx.Done():
		reject(w, 503)
		return
	}
	reply, err := db.worker(ctx, c)
	if err != nil {
		reject(w, 503)
		return
	}
	workerJSON(w, reply)
}

// A partial migration or an overprivileged runtime must not receive traffic.
func (d database) workerReady(ctx context.Context) bool {
	var ok bool
	err := d.QueryRowContext(ctx, `SELECT
  has_table_privilege('ai_worker_job','SELECT') AND has_table_privilege('ai_worker_job','INSERT')
  AND has_table_privilege('ai_worker_job','UPDATE') AND has_table_privilege('ai_worker_job','DELETE')
  AND NOT has_table_privilege('ai_worker_job','TRUNCATE,TRIGGER,REFERENCES')
  AND NOT has_table_privilege('ai_budget','DELETE,TRUNCATE')
  AND NOT has_table_privilege('ai_attempt','DELETE,TRUNCATE')
  AND NOT EXISTS (SELECT ai_attempt.actor FROM ai_attempt, ai_budget LIMIT 0)
  AND NOT EXISTS (SELECT `+workerColumns+` FROM ai_worker_job LIMIT 0)`).Scan(&ok)
	return err == nil && ok
}

func (d database) worker(ctx context.Context, c workerCommand) (workerReply, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return workerReply{}, err
	}
	defer tx.Rollback()
	// Serialize the single device across replicas. No network calls to IAM under lock.
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext('hhc-ai-worker'),1)"); err != nil {
		return workerReply{}, err
	}
	var now int64
	if err = tx.QueryRowContext(ctx, "SELECT floor(extract(epoch from clock_timestamp()))::bigint").Scan(&now); err != nil {
		return workerReply{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ai_worker_job SET state=CASE WHEN state='running' THEN 'unknown' ELSE 'expired' END
 WHERE (state='queued' AND created_at <= $1) OR (state='claimed' AND updated_at <= $1)
 OR (state='running' AND (updated_at <= $1 OR started_at <= $2))
 OR (state IN ('queued','claimed') AND print_until>0 AND print_until<=$3)`, now-120, now-14400, now); err != nil {
		return workerReply{}, err
	}
	reply, err := c.apply(ctx, tx, now)
	if err != nil {
		return workerReply{}, err
	}
	return reply, tx.Commit()
}

const workerColumns = "job_id,source_id,state,file_count,created_at,started_at,updated_at,actor,session_binding,print_until"

func (j *splitJob) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&j.ID, &j.Source, &j.State, &j.Count, &j.Created, &j.Started, &j.Updated, &j.Actor, &j.Session, &j.PrintUntil)
}

func (c workerCommand) apply(ctx context.Context, tx *sql.Tx, now int64) (workerReply, error) {
	cutoff := now - 30*86400
	conflict := workerReply{Status: 409}
	done := workerReply{Status: 204}
	var j splitJob
	switch c.Action {
	case "list":
		rows, err := tx.QueryContext(ctx, "SELECT "+workerColumns+` FROM ai_worker_job WHERE actor=$1 AND print_until=0 AND (created_at>$2 OR state='unknown') ORDER BY created_at DESC,job_id LIMIT 1000`, c.Actor, cutoff)
		if err != nil {
			return workerReply{}, err
		}
		defer rows.Close()
		result := workerReply{Status: 200, Jobs: []splitJob{}}
		for rows.Next() {
			if err = j.scan(rows); err != nil {
				return workerReply{}, err
			}
			j.Actor, j.Session = "", ""
			result.Jobs = append(result.Jobs, j)
		}
		return result, rows.Err()
	case "submit", "print":
		if c.Until <= now || c.Until > now+120 {
			return workerReply{Status: 403}, nil
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM ai_worker_job WHERE created_at<=$1 AND state IN ('completed','failed','expired')", cutoff); err != nil {
			return workerReply{}, err
		}
		err := tx.QueryRowContext(ctx, `SELECT job_id,actor,print_until FROM ai_worker_job
 WHERE (source_id=$1 AND state<>'expired')
    OR ($2 AND print_until>0 AND state='unknown' AND actor=$3 AND session_binding=$4)
 ORDER BY (source_id=$1) DESC LIMIT 1`, c.Source, c.Action == "print", c.Actor, c.Session).Scan(&j.ID, &j.Actor, &j.PrintUntil)
		if err == nil {
			if j.Actor != c.Actor || (j.PrintUntil != 0) != (c.Action == "print") {
				return conflict, nil
			}
			return workerReply{Status: 200, Job: splitJob{ID: j.ID}}, nil
		}
		if err != sql.ErrNoRows {
			return workerReply{}, err
		}
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM ai_worker_job").Scan(&count); err != nil {
			return workerReply{}, err
		}
		if count >= 1000 {
			return workerReply{Status: 429}, nil
		}
		if c.Action == "print" {
			j.ID, j.PrintUntil = c.ID, c.Until
		} else {
			j.ID = uuid.NewString()
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO ai_worker_job(job_id,source_id,actor,session_binding,state,created_at,updated_at,print_until)
   VALUES ($1,$2,$3,$4,'queued',$5,$5,$6) ON CONFLICT DO NOTHING RETURNING job_id`, j.ID, c.Source, c.Actor, c.Session, now, j.PrintUntil).Scan(&j.ID)
		if err == sql.ErrNoRows {
			return conflict, nil
		}
		return workerReply{Status: 200, Job: j}, err
	case "pending":
		err := j.scan(tx.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM ai_worker_job WHERE state='queued'"))
		if err == sql.ErrNoRows {
			return done, nil
		}
		return workerReply{Status: 200, Job: j}, err
	}
	err := j.scan(tx.QueryRowContext(ctx, "SELECT "+workerColumns+" FROM ai_worker_job WHERE job_id=$1 FOR UPDATE", c.ID))
	if err == sql.ErrNoRows {
		return workerReply{Status: 404}, nil
	}
	if err != nil {
		return workerReply{}, err
	}
	switch c.Action {
	case "lookup":
		return workerReply{Status: 200, Job: j}, nil
	case "claim":
		if j.State != "queued" || j.Actor != c.Actor || j.Session != c.Session {
			return conflict, nil
		}
		j.State = "claimed"
		done = workerReply{Status: 200, Job: splitJob{ID: j.ID, Source: j.Source, Updated: now}}
	case "report":
		if j.PrintUntil != 0 {
			// A print running ACK releases bytes exactly once. A late status
			// cannot turn an uncertain submission into a retryable failure.
			if j.State == "unknown" && c.State != "running" || j.State == "expired" && c.State == "failed" {
				// Acknowledge late terminal receipts without clearing the block
				// or wedging unrelated audio polls.
				return done, nil
			}
			if c.State == "running" && j.State != "claimed" || c.State == "completed" && c.Count != 1 {
				return conflict, nil
			}
		}
		if !j.active() {
			if (j.State == c.State && j.Count == c.Count) || (j.State == "expired" && c.State == "unknown") {
				return done, nil
			}
			if j.State != "unknown" || c.State == "running" {
				return conflict, nil
			}
		}
		if j.State == "queued" || (c.State == "completed" && j.Started == 0) {
			return conflict, nil
		}
		if c.State == "running" {
			if c.Actor != j.Actor || c.Session != j.Session {
				return conflict, nil
			}
			if j.State == "claimed" {
				j.Started = now
			}
		}
		if j.State == "claimed" && c.State == "unknown" {
			c.State = "expired"
		}
		j.State, j.Count = c.State, c.Count
	default:
		return conflict, nil
	}
	_, err = tx.ExecContext(ctx, "UPDATE ai_worker_job SET state=$2,file_count=$3,started_at=$4,updated_at=$5 WHERE job_id=$1", j.ID, j.State, j.Count, j.Started, now)
	return done, err
}
