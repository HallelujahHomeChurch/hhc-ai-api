package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// In micro-USD. The total and workload caps span both providers; each
// provider's guaranteed allocations are protected from the other workloads.
type budgetPolicy struct {
	total     int64
	workloads map[string]map[string]int64
}

func parseBudget(raw string, providers map[string]int64, plans map[string]policy) (*budgetPolicy, error) {
	if raw == "" {
		return nil, nil
	}
	var cfg map[string]json.RawMessage
	if !unique(json.NewDecoder(strings.NewReader(raw)), 0) || json.Unmarshal([]byte(raw), &cfg) != nil || len(cfg) != 2 {
		return nil, ErrUnavailable
	}
	b := &budgetPolicy{}
	if json.Unmarshal(cfg["total"], &b.total) != nil || b.total <= 0 || b.total > providers["azure"]+providers["openai"] ||
		json.Unmarshal(cfg["workloads"], &b.workloads) != nil || len(b.workloads) == 0 {
		return nil, ErrUnavailable
	}
	protected := map[string]int64{}
	for work, limits := range b.workloads {
		_, enabled := plans[work]
		if !enabled || owner[work] == "" || limits["cap"] <= 0 || limits["cap"] > b.total {
			return nil, ErrUnavailable
		}
		for field, n := range limits {
			if field == "cap" {
				continue
			}
			if (field != "openai" && field != "azure") || n <= 0 || n > providers[field] {
				return nil, ErrUnavailable
			}
			protected[field] += n
		}
		if limits["openai"]+limits["azure"] > limits["cap"] {
			return nil, ErrUnavailable
		}
	}
	if protected["openai"] > providers["openai"] || protected["azure"] > providers["azure"] ||
		protected["openai"]+protected["azure"] > b.total {
		return nil, ErrUnavailable
	}
	return b, nil
}

// Check the post-insert balance, including the proposed hold. Reusing the
// existing Taipei-month attempt ledger counts prior activity on activation.
func (b *budgetPolicy) check(ctx context.Context, tx *sql.Tx, period string, a attempt) error {
	rows, err := tx.QueryContext(ctx, `select provider,workload,
 sum(charged + case when state in ('pending','unknown') then reserved else 0 end)
 from ai_attempt where period=$1 group by provider,workload`, period)
	if err != nil {
		return err
	}
	defer rows.Close()
	var total, provider, workload int64
	// Count each protected allocation once, even before the first use.
	for _, limits := range b.workloads {
		total += limits["openai"] + limits["azure"]
		provider += limits[a.Provider]
	}
	for rows.Next() {
		var p, w string
		var spent int64
		if err := rows.Scan(&p, &w, &spent); err != nil {
			return err
		}
		// Actual usage consumes its own guarantee before the shared pool.
		extra := max(int64(0), spent-b.workloads[w][p])
		total += extra
		if p == a.Provider {
			provider += extra
		}
		if w == a.Workload {
			workload += spent
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cap := b.workloads[a.Workload]["cap"]
	if total > b.total || provider > a.Cap || (cap > 0 && workload > cap) {
		return errCap
	}
	return nil
}
