import { useState } from "react";
import { useResource } from "../data/useResource";
import { Async, CATEGORY_LABEL, Card, Money, Page } from "../app/ui";

type Month = {
  month: string;
  plan: number;
  income: number;
  spent: number;
  allocated: number;
  unallocated: number;
  overspend_open: number;
  savings_planned: number;
  savings_verified: number;
  ef_percent: number;
  reviewed: number;
  accuracy_pct: number | null;
  goals: { name: string; saved: number; target: number; percent: number }[];
  category_changes: { category_id: string; this: number; last: number }[];
  biggest: { id: string; date: string; description: string; amount: number }[];
};
type Year = {
  year: number;
  months: number;
  income: number;
  spent: number;
  saved_pct: number;
  overspend_months: number;
  top_categories: { category_id: string; total: number }[];
  biggest_month: string;
  quietest_month: string;
  goals_done: string[];
};
type Groups = { groups: { categories: { id: string; name: string }[] }[] };

const prevMonth = (m: string) => {
  const [y, mo] = m.split("-").map(Number);
  const d = new Date(Date.UTC(y, mo - 2, 1));
  return `${d.getUTCFullYear()}-${String(d.getUTCMonth() + 1).padStart(2, "0")}`;
};

export default function Recap() {
  const home = useResource<{ month: string }>("/home");
  const cats = useResource<Groups>("/categories");
  const [pick, setPick] = useState("");
  const month = pick || (home.data ? prevMonth(home.data.month) : "");
  const rec = useResource<Month>(month ? `/months/${month}/recap` : null);
  const year = useResource<Year>(month ? `/years/${month.slice(0, 4)}/review` : null);
  return (
    <Page title="how it went">
      <label className="field">
        month
        <input type="month" value={month} onChange={(e) => setPick(e.target.value)} />
      </label>
      <Async res={rec}>
        {(r) => (
          <>
            <Card title={`${r.month} in short`}>
              <ul className="list">
                <li>
                  <span className="grow">plan</span>
                  <Money cents={r.plan} />
                </li>
                <li>
                  <span className="grow">came in</span>
                  <Money cents={r.income} />
                </li>
                <li>
                  <span className="grow">went out</span>
                  <Money cents={r.spent} />
                </li>
                <li>
                  <span className="grow">still uncategorized</span>
                  <Money cents={r.unallocated} />
                </li>
                {r.overspend_open > 0 && (
                  <li>
                    <span className="grow">overspent and not yet covered</span>
                    <Money cents={r.overspend_open} />
                  </li>
                )}
                <li>
                  <span className="grow">savings moved</span>
                  <span>
                    <Money cents={r.savings_verified} /> of <Money cents={r.savings_planned} />
                  </span>
                </li>
              </ul>
              {r.accuracy_pct !== null && (
                <p className="muted">
                  you looked at {r.reviewed}; sofar's first guess was right {r.accuracy_pct}% of the time.
                </p>
              )}
            </Card>
            {r.goals.length > 0 && (
              <Card title="goals">
                <ul className="list">
                  {r.goals.map((g) => (
                    <li key={g.name}>
                      <span className="grow">{g.name}</span>
                      <span>{g.percent}%</span>
                    </li>
                  ))}
                </ul>
              </Card>
            )}
            <Card title="what moved most">
              <ul className="list">
                {r.category_changes.slice(0, 6).map((c) => (
                  <li key={c.category_id}>
                    <span className="grow">{CATEGORY_LABEL(c.category_id, cats.data?.groups)}</span>
                    <span>
                      <Money cents={c.this} /> <span className="muted">was </span>
                      <Money cents={c.last} />
                    </span>
                  </li>
                ))}
              </ul>
            </Card>
            <Card title="biggest purchases">
              <ul className="list">
                {r.biggest.map((b) => (
                  <li key={b.id}>
                    <span className="grow">
                      {b.date} · {b.description}
                    </span>
                    <Money cents={b.amount} />
                  </li>
                ))}
              </ul>
            </Card>
            <p>
              <a href={`/api/v1/months/${r.month}/recap.svg`} target="_blank" rel="noreferrer">
                open as a picture
              </a>
            </p>
          </>
        )}
      </Async>
      <Async res={year} empty={(y) => y.months < 2 && false}>
        {(y) => (
          <Card title={`${y.year} so far`}>
            <p>
              {y.months} months. you kept {y.saved_pct}% of what came in. {y.overspend_months === 0 ? "no month ended overspent." : `${y.overspend_months} month${y.overspend_months === 1 ? "" : "s"} ended overspent.`}
            </p>
            <p className="muted">
              busiest month {y.biggest_month || "-"}, quietest {y.quietest_month || "-"}
            </p>
            {y.goals_done?.length > 0 && <p>finished: {y.goals_done.join(", ")}</p>}
            <ul className="list">
              {y.top_categories.slice(0, 5).map((c) => (
                <li key={c.category_id}>
                  <span className="grow">{CATEGORY_LABEL(c.category_id, cats.data?.groups)}</span>
                  <Money cents={c.total} />
                </li>
              ))}
            </ul>
          </Card>
        )}
      </Async>
    </Page>
  );
}
