package api

import (
	"net/http"
	"strconv"

	"github.com/alec-jensen/sofar/internal/budget"
	"github.com/alec-jensen/sofar/internal/civil"
	"github.com/alec-jensen/sofar/internal/httpx"
	"github.com/alec-jensen/sofar/internal/money"
)

// canAfford answers "should i buy this?" (S10): it runs the month with the
// purchase added, in memory, and says whether it fits and, if not, which
// source would be hit. It informs only and writes nothing.
func (s *server) canAfford(w http.ResponseWriter, r *http.Request) {
	amount, err := strconv.ParseInt(r.URL.Query().Get("amount"), 10, 64)
	if err != nil || amount <= 0 || amount > 1_000_000_000 {
		httpx.Fail(w, http.StatusBadRequest, "invalid_input", "amount is a positive number of cents.")
		return
	}
	ym := s.currentMonth()
	if _, err := s.Recompute.Recompute(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	res, err := s.Recompute.Preview(r.Context(), ym, func(mi *budget.MonthInputs) {
		mi.Outflows = append(append([]budget.Outflow(nil), mi.Outflows...), budget.Outflow{ID: "can-afford", Seq: 1 << 40, Date: ymLast(mi), Bucket: budget.BucketSpending, Amount: money.Cents(amount)})
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	over := int64(res.After.OverspendGross - res.Before.OverspendGross)
	out := map[string]any{
		"amount": amount, "fits": over == 0, "spend_left_before": int64(res.Before.SpendLeft), "spend_left_after": int64(res.After.SpendLeft),
		"overspend": over, "source": nil, "per_day_after": int64(res.After.PerDay),
	}
	if over > 0 {
		// the first source that could cover it, in the order the cover sheet suggests; informs only
		src := "next_month"
		for _, c := range []struct {
			id   budget.EnvelopeID
			name string
		}{{budget.EnvDiscretionary, "discretionary"}, {budget.EnvSavings, "savings"}} {
			if int64(res.Before.Envelopes[c.id]) >= over {
				src = c.name
				break
			}
		}
		out["source"] = src
	}
	httpx.Respond(w, out)
}

func ymLast(mi *budget.MonthInputs) civil.Date { return mi.Month.Last() }
