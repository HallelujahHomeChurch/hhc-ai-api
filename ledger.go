package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed schema.sql
var schema string
var errCap = errors.New("local budget")
var errExpired = errors.New("expired continuation")
var errDuplicate = errors.New("duplicate")

type attempt struct {
	ID, Provider, Workload, Model string
	Reserve, Cap                  int64
	Binding                       []byte
	Actor                         string
}
type ledger interface {
	reserve(context.Context, attempt) error
	finish(context.Context, attempt, string, int64, int64, int64, int) error
}
type database struct {
	*sql.DB
	budget *budgetPolicy
}

// An attempt is committed before contacting either upstream. Never keep row
// locks across HTTP. Unknown outcomes stay reserved until reconciled.
func (d database) reserve(ctx context.Context, a attempt) error {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if (a.Workload == "line" || a.Workload == "embedding") && a.Provider == "azure" {
		// Consume the challenge in the same transaction as the Azure hold.
		// Only a still-unconsumed binding proves expiry is unbilled.
		var live bool
		e := tx.QueryRowContext(ctx, `update ai_attempt set binding=null where request_id=$1 and provider='openai' and workload=$3 and state='exhausted' and binding=$2 returning updated_at>clock_timestamp()-interval '10 seconds'`, a.ID, a.Binding, a.Workload).Scan(&live)
		if e == sql.ErrNoRows {
			return errDuplicate
		}
		if e != nil {
			return e
		}
		if !live {
			return errExpired
		}
		a.Binding = nil
	}
	var period string
	if err = tx.QueryRowContext(ctx, `select to_char(now() at time zone 'Asia/Taipei','YYYY-MM-01')`).Scan(&period); err != nil {
		return err
	}
	if d.budget != nil {
		// Serialize admissions across providers. The next READ COMMITTED
		// statement sees all earlier holds, even after waiting on this lock.
		if _, err = tx.ExecContext(ctx, `select pg_advisory_xact_lock(hashtext('hhc-ai-budget'),hashtext($1))`, period); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `insert into ai_budget(period,provider) values($1,$2) on conflict do nothing`, period, a.Provider)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into ai_attempt(request_id,provider,period,workload,model,reserved,binding,actor) values($1,$2,$3,$4,$5,$6,$7,nullif($8,''))`, a.ID, a.Provider, period, a.Workload, a.Model, a.Reserve, a.Binding, a.Actor)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return errDuplicate
		}
		return err
	}
	res, err := tx.ExecContext(ctx, `update ai_budget set reserved=reserved+$3 where period=$1 and provider=$2 and reserved+charged+$3<=$4`, period, a.Provider, a.Reserve, a.Cap)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errCap
	}
	if d.budget != nil {
		if err := d.budget.check(ctx, tx, period, a); err != nil {
			return err
		}
	}
	// A continuation can expire while waiting on the monthly budget row.
	// Recheck against the database clock after the final blocking write.
	if (a.Workload == "line" || a.Workload == "embedding") && a.Provider == "azure" {
		var live bool
		if err := tx.QueryRowContext(ctx, `select updated_at>clock_timestamp()-interval '10 seconds' from ai_attempt where request_id=$1 and provider='openai'`, a.ID).Scan(&live); err != nil {
			return err
		}
		if !live {
			return errExpired
		}
	}
	return tx.Commit()
}
func (d database) finish(ctx context.Context, a attempt, state string, in, out, cost int64, status int) error {
	// Only a known rejection releases a reservation without reported usage.
	res, err := d.ExecContext(ctx, `with settled as (
 update ai_attempt set state=$3,binding=case when $3='exhausted' then binding else null end,updated_at=now(),input_tokens=$4,output_tokens=$5,charged=$6,status=$7
 where request_id=$1 and provider=$2 and state='pending' returning period,provider,reserved)
 update ai_budget b set reserved=b.reserved-(case when $3='unknown' then 0 else s.reserved end),charged=b.charged+$6
 from settled s where b.period=s.period and b.provider=s.provider`, a.ID, a.Provider, state, in, out, cost, status)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errDuplicate
	}
	return nil
}

type total struct {
	Workload, Provider, Model, State                                 string
	Attempts, InputTokens, OutputTokens, EstimatedMicros, HeldMicros int64
}

func (d database) report(ctx context.Context) ([]total, error) {
	rows, err := d.QueryContext(ctx, `select workload,provider,model,state,count(*),sum(input_tokens),sum(output_tokens),sum(charged),
 sum(case when state in ('pending','unknown') then reserved else 0 end)
 from ai_attempt where period=date_trunc('month',now() at time zone 'Asia/Taipei')::date group by 1,2,3,4 order by 1,2,3,4`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []total{}
	for rows.Next() {
		var t total
		if err := rows.Scan(&t.Workload, &t.Provider, &t.Model, &t.State, &t.Attempts, &t.InputTokens, &t.OutputTokens, &t.EstimatedMicros, &t.HeldMicros); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}
