package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// All amounts are micro-USD. Each row counts provider attempts, including
// unbilled rejections and quota handoffs, not distinct user requests.
type usageRow struct {
	Workload     string `json:"workload"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	Actor        string `json:"actor"`
	State        string `json:"state"`
	Attempts     int64  `json:"attempts"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	Charged      int64  `json:"charged"`
	Held         int64  `json:"held"`
}

type usageReport struct {
	Month     string                      `json:"month"`
	Caps      map[string]int64            `json:"caps"`
	Total     int64                       `json:"total"`
	Workloads map[string]map[string]int64 `json:"workloads"`
	Rows      []usageRow                  `json:"rows"`
}

// This private read requires the WebUI service credential. The account
// sidecar checks the global admin role before requesting or returning it.
func (s *service) serveUsage(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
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
	report, err := db.monthlyUsage(ctx, s.caps)
	if err != nil {
		reject(w, 503)
		return
	}
	json.NewEncoder(w).Encode(report)
}

func (d database) monthlyUsage(ctx context.Context, caps map[string]int64) (usageReport, error) {
	report := usageReport{
		Caps: caps, Total: caps["openai"] + caps["azure"],
		Workloads: map[string]map[string]int64{}, Rows: []usageRow{},
	}
	if d.budget != nil {
		report.Total, report.Workloads = d.budget.total, d.budget.workloads
	}
	// Use one database month even on a rollover, including an empty month.
	rows, err := d.QueryContext(ctx, `
 with month as (select date_trunc('month',now() at time zone 'Asia/Taipei')::date as period)
 select to_char(period,'YYYY-MM'),coalesce(workload,''),coalesce(provider,''),
 coalesce(model,''),coalesce(actor,''),coalesce(state,''),count(request_id),
 coalesce(sum(input_tokens),0),coalesce(sum(output_tokens),0),coalesce(sum(charged),0),
 sum(case when state in ('pending','unknown') then reserved else 0 end)
 from month left join ai_attempt using (period)
 group by 1,2,3,4,5,6 order by 2,3,4,5,6`)
	if err != nil {
		return usageReport{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var v usageRow
		if err := rows.Scan(&report.Month, &v.Workload, &v.Provider, &v.Model, &v.Actor,
			&v.State, &v.Attempts, &v.InputTokens, &v.OutputTokens, &v.Charged, &v.Held); err != nil {
			return usageReport{}, err
		}
		if v.Attempts != 0 {
			report.Rows = append(report.Rows, v)
		}
	}
	return report, rows.Err()
}
