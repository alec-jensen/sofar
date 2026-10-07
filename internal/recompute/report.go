package recompute

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
)

// MonthReport is one month a full recompute changed: the engine version it was computed with before and after, and
// every headline number that moved. After an engine upgrade this is the explanation of what changed and by how much.
type MonthReport struct {
	Month      civil.YearMonth `json:"month"`
	FromEngine int             `json:"from_engine"`
	ToEngine   int             `json:"to_engine"`
	Changes    []Change        `json:"changes"`
}

type stored struct {
	engine int
	state  budget.MonthState
}

func (s *Service) storedSnapshots(ctx context.Context) (map[civil.YearMonth]stored, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT month, engine_version, state FROM month_snapshots`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[civil.YearMonth]stored{}
	for rows.Next() {
		var month time.Time
		var v int
		var raw []byte
		if err = rows.Scan(&month, &v, &raw); err != nil {
			return nil, err
		}
		var st budget.MonthState
		if err = json.Unmarshal(raw, &st); err != nil {
			return nil, err
		}
		out[civil.DateOf(month).Month()] = stored{v, st}
	}
	return out, rows.Err()
}

// RecomputeAllReport recomputes every month from scratch and reports which months came out different and why. A month
// whose inputs and engine are unchanged does not appear. A month that appears has a changed engine version, changed
// numbers, or both; the changes name each number that moved.
func (s *Service) RecomputeAllReport(ctx context.Context) (Result, []MonthReport, error) {
	before, err := s.storedSnapshots(ctx)
	if err != nil {
		return Result{}, nil, err
	}
	res, err := s.RecomputeAll(ctx)
	if err != nil {
		return res, nil, err
	}
	after, err := s.storedSnapshots(ctx)
	if err != nil {
		return res, nil, err
	}
	var out []MonthReport
	for m, a := range after {
		b, had := before[m]
		if !had {
			continue
		}
		ch := Diff(b.state, a.state)
		if len(ch) == 0 && b.engine == a.engine {
			continue
		}
		out = append(out, MonthReport{Month: m, FromEngine: b.engine, ToEngine: a.engine, Changes: ch})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month.Before(out[j].Month) })
	return res, out, nil
}
