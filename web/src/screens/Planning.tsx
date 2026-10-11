import { useState } from "react";
import { ApiError, del, post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, Status, useToast } from "../app/ui";
import { toCents } from "./Money";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");
const ymText = (m: unknown): string => {
  if (typeof m === "string") return m;
  const o = m as { Y?: number; M?: number } | null;
  return o && o.Y ? `${o.Y}-${String(o.M).padStart(2, "0")}` : "";
};

function useForm<T extends Record<string, string>>(init: T) {
  const [v, setV] = useState(init);
  const [err, setErr] = useState("");
  return { v, set: (k: keyof T, x: string) => setV({ ...v, [k]: x }), reset: () => setV(init), err, setErr };
}

function Err({ text }: { text: string }) {
  return text ? (
    <p className="state state-error" role="alert">
      {text}
    </p>
  ) : null;
}

// ---- net worth (S19.13, S19.14) ----

type Line = { id: string; name: string; type: string; side: "asset" | "liability"; value: number; native: number; currency: string; as_of: string | null; manual: boolean; flag?: string };
type Overview = { home_currency: string; total: number; assets: number; liabilities: number; lines: Line[] };

export function NetWorth() {
  const res = useResource<Overview>("/net-worth");
  const hist = useResource<{ points: { date: string; total: number }[] }>("/net-worth/history");
  const f = useForm({ name: "", kind: "asset", category: "other", value: "" });
  const toast = useToast();
  return (
    <Page title="net worth">
      <Async res={res}>
        {(d) => (
          <>
            <Card>
              <p className="muted">what you own minus what you owe, in {d.home_currency}</p>
              <p className="big">
                <Money cents={d.total} />
              </p>
              <div className="row">
                <span>
                  owned <Money cents={d.assets} />
                </span>
                <span>
                  owed <Money cents={d.liabilities} />
                </span>
              </div>
              <Async res={hist} empty={(h) => h.points.length < 2 && "history appears after a few days"}>
                {(h) => {
                  const first = h.points[0],
                    last = h.points[h.points.length - 1];
                  return (
                    <p className="muted">
                      {last.total >= first.total ? "up" : "down"} <Money cents={Math.abs(last.total - first.total)} /> since {first.date}
                    </p>
                  );
                }}
              </Async>
            </Card>
            <Card title="everything">
              <ul className="list stack-list">
                {d.lines.map((l) => (
                  <li key={l.id}>
                    <div className="row">
                      <span className="grow">
                        {l.name} <span className="muted">{l.type.replace(/_/g, " ")}</span>
                        {l.currency !== d.home_currency && (
                          <span className="muted">
                            {" "}
                            · {l.currency}
                          </span>
                        )}
                      </span>
                      <span>
                        {l.side === "liability" ? "−" : ""}
                        <Money cents={l.value} />
                      </span>
                    </div>
                    {l.flag && <Status kind="warn">{l.flag}</Status>}
                  </li>
                ))}
              </ul>
            </Card>
          </>
        )}
      </Async>
      <Card title="add something by hand">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            f.setErr("");
            try {
              await post("/assets", { name: f.v.name, kind: f.v.kind, category: f.v.category, value: toCents(f.v.value), on: new Date().toISOString().slice(0, 10) });
              f.reset();
              toast("added");
              bump();
            } catch (x) {
              f.setErr(errText(x));
            }
          }}
        >
          <label className="field">
            name
            <input value={f.v.name} onChange={(e) => f.set("name", e.target.value)} />
          </label>
          <div className="row">
            <label className="field grow">
              it is
              <select value={f.v.kind} onChange={(e) => f.set("kind", e.target.value)}>
                <option value="asset">something i own</option>
                <option value="liability">something i owe</option>
              </select>
            </label>
            <label className="field grow">
              worth about
              <input inputMode="decimal" value={f.v.value} onChange={(e) => f.set("value", e.target.value)} placeholder="$" />
            </label>
          </div>
          <Err text={f.err} />
          <button className="button" disabled={!f.v.name.trim() || !f.v.value}>
            add
          </button>
        </form>
      </Card>
    </Page>
  );
}

// ---- debts (S19.11) ----

type Debt = { id: string; name: string; apr_bp: number; minimum: number; balance: number; paid_off_on: string | null };
type LoanRow = { n: number; month: unknown; payment: number; interest: number; principal: number; balance: number };

function Schedule({ id, extra }: { id: string; extra: string }) {
  const res = useResource<{ payment: number; total_interest: number; rows: LoanRow[] }>(`/debts/${id}/schedule?extra=${toCents(extra)}`);
  return (
    <Async res={res} empty={(d) => d.rows.length === 0 && "this debt has no terms to build a schedule from. add a starting amount and a number of months."}>
      {(d) => (
        <div className="stack">
          <p>
            each payment <Money cents={d.payment} exact />, <Money cents={d.total_interest} /> in interest over {d.rows.length} months
          </p>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">month</th>
                  <th scope="col">paid</th>
                  <th scope="col">interest</th>
                  <th scope="col">principal</th>
                  <th scope="col">left</th>
                </tr>
              </thead>
              <tbody>
                {d.rows.map((r) => (
                  <tr key={r.n}>
                    <th scope="row">{ymText(r.month)}</th>
                    <td>
                      <Money cents={r.payment} exact />
                    </td>
                    <td>
                      <Money cents={r.interest} exact />
                    </td>
                    <td>
                      <Money cents={r.principal} exact />
                    </td>
                    <td>
                      <Money cents={r.balance} exact />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </Async>
  );
}

type Plan = { strategy: string; months: number; total_interest: number; total_paid: number; payoffs: { id: string; name: string; month: unknown; months: number; interest: number }[]; never_paid_off: string[] };

export function Debts() {
  const debts = useResource<{ items: Debt[] }>("/debts");
  const [extra, setExtra] = useState("");
  const plans = useResource<{ plans: Plan[]; goal_extra: number }>(`/debts/plan?extra=${toCents(extra)}`);
  const f = useForm({ name: "", apr: "", minimum: "", balance: "" });
  const [sched, setSched] = useState("");
  const toast = useToast();
  return (
    <Page title="debts">
      <Async res={debts} empty={(d) => d.items.length === 0 && "no debts tracked yet"}>
        {(d) => (
          <Card title="what you owe">
            <ul className="list">
              {d.items.map((x) => (
                <li key={x.id}>
                  <span className="grow">
                    {x.name} <span className="muted">{(x.apr_bp / 100).toFixed(2)}% · at least <Money cents={x.minimum} /> a month</span>
                  </span>
                  {x.paid_off_on ? (
                    <Status kind="ok">paid off</Status>
                  ) : (
                    <>
                      <Money cents={x.balance} />
                      <button className="button" aria-expanded={sched === x.id} onClick={() => setSched(sched === x.id ? "" : x.id)}>
                        schedule
                      </button>
                      <button
                        className="button"
                        onClick={async () => {
                          await post(`/debts/${x.id}/paid-off`, {});
                          bump();
                        }}
                      >
                        paid off
                      </button>
                    </>
                  )}
                </li>
              ))}
            </ul>
          </Card>
        )}
      </Async>
      {sched && (
        <Card title="month by month">
          <Schedule id={sched} extra={extra} />
        </Card>
      )}
      {(debts.data?.items.filter((x) => !x.paid_off_on).length ?? 0) > 0 && (
        <Card title="ways to pay it down">
          <label className="field">
            extra each month
            <input inputMode="decimal" value={extra} onChange={(e) => setExtra(e.target.value)} placeholder="$0" />
          </label>
          <Async res={plans}>
            {(d) => (
              <div className="stack">
                {d.goal_extra > 0 && !extra && (
                  <p className="muted">
                    your debt goal sets aside <Money cents={d.goal_extra} /> a month; try that above.
                  </p>
                )}
                {d.plans.map((p) => (
                  <section key={p.strategy} className="card card-quiet" aria-label={p.strategy}>
                    <h3>{p.strategy === "avalanche" ? "avalanche: highest rate first" : "snowball: smallest balance first"}</h3>
                    {p.never_paid_off?.length ? (
                      <p className="state state-error">
                        at this payment {p.never_paid_off.join(", ")} never gets paid off: the interest is more than the minimum.
                      </p>
                    ) : (
                      <p>
                        done in {p.months} months, <Money cents={p.total_interest} /> in interest
                      </p>
                    )}
                    <ol className="muted">
                      {p.payoffs.map((x) => (
                        <li key={x.id}>
                          {x.name} by {ymText(x.month)}
                        </li>
                      ))}
                    </ol>
                  </section>
                ))}
              </div>
            )}
          </Async>
        </Card>
      )}
      <Card title="add a debt">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            f.setErr("");
            try {
              await post("/debts", { name: f.v.name, apr_bp: Math.round(Number(f.v.apr) * 100), minimum: toCents(f.v.minimum), balance: toCents(f.v.balance) });
              f.reset();
              toast("added");
              bump();
            } catch (x) {
              f.setErr(errText(x));
            }
          }}
        >
          <label className="field">
            name
            <input value={f.v.name} onChange={(e) => f.set("name", e.target.value)} />
          </label>
          <div className="row">
            <label className="field grow">
              yearly rate (%)
              <input inputMode="decimal" value={f.v.apr} onChange={(e) => f.set("apr", e.target.value)} />
            </label>
            <label className="field grow">
              minimum a month
              <input inputMode="decimal" value={f.v.minimum} onChange={(e) => f.set("minimum", e.target.value)} />
            </label>
            <label className="field grow">
              balance
              <input inputMode="decimal" value={f.v.balance} onChange={(e) => f.set("balance", e.target.value)} />
            </label>
          </div>
          <Err text={f.err} />
          <button className="button" disabled={!f.v.name.trim() || !f.v.balance}>
            add debt
          </button>
        </form>
      </Card>
    </Page>
  );
}

// ---- trips (S19.21) ----

type Trip = { id: string; name: string; destination: string; starts_on: string; ends_on: string; tag: string; soft_target: number | null };
type TripReport = { spent: number; per_day: number; days: number; by_category: { key: string; label: string; total: number }[]; target_pct: number | null };

function TripCard({ t }: { t: Trip }) {
  const [open, setOpen] = useState(false);
  const rep = useResource<TripReport>(open ? `/trips/${t.id}/report` : null);
  const cand = useResource<{ candidates: { id: string; date: string; description: string; amount: number }[] }>(open ? `/trips/${t.id}/candidates` : null);
  const toast = useToast();
  return (
    <section className="card card-quiet" aria-label={t.name}>
      <div className="row">
        <div className="grow">
          <b>{t.name}</b>
          <div className="muted">
            {t.destination} · {t.starts_on} to {t.ends_on}
          </div>
        </div>
        <button className="button" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "hide" : "open"}
        </button>
      </div>
      {open && (
        <>
          <Async res={rep}>
            {(r) => (
              <div className="stack">
                <p>
                  spent <Money cents={r.spent} /> over {r.days} days, about <Money cents={r.per_day} /> a day
                  {r.target_pct !== null && ` (${r.target_pct}% of what you set aside)`}
                </p>
                <ul className="list">
                  {r.by_category.map((c) => (
                    <li key={c.key}>
                      <span className="grow">{c.label}</span>
                      <Money cents={c.total} />
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </Async>
          <Async res={cand} empty={(c) => c.candidates.length === 0 && "nothing else looks like part of this trip"}>
            {(c) => (
              <div className="stack">
                <p className="muted">these look like part of the trip. tagging them is one undoable change.</p>
                <ul className="list">
                  {c.candidates.slice(0, 8).map((x) => (
                    <li key={x.id}>
                      <span className="grow">
                        {x.date} · {x.description}
                      </span>
                      <Money cents={x.amount} />
                    </li>
                  ))}
                </ul>
                <button
                  className="button"
                  onClick={async () => {
                    await post(`/trips/${t.id}/tag`, { ids: c.candidates.map((x) => x.id) });
                    toast(`tagged ${c.candidates.length}`);
                    bump();
                  }}
                >
                  tag them all
                </button>
              </div>
            )}
          </Async>
        </>
      )}
    </section>
  );
}

export function Trips() {
  const res = useResource<{ items: Trip[] }>("/trips");
  const f = useForm({ name: "", destination: "", starts_on: "", ends_on: "", soft_target: "" });
  const toast = useToast();
  return (
    <Page title="trips">
      <Async res={res} empty={(d) => d.items.length === 0 && "no trips yet"}>
        {(d) => (
          <div className="stack">
            {d.items.map((t) => (
              <TripCard key={t.id} t={t} />
            ))}
          </div>
        )}
      </Async>
      <Card title="plan a trip">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            f.setErr("");
            try {
              await post("/trips", { name: f.v.name, destination: f.v.destination, starts_on: f.v.starts_on, ends_on: f.v.ends_on, soft_target: toCents(f.v.soft_target) });
              f.reset();
              toast("added");
              bump();
            } catch (x) {
              f.setErr(errText(x));
            }
          }}
        >
          <label className="field">
            name
            <input value={f.v.name} onChange={(e) => f.set("name", e.target.value)} />
          </label>
          <label className="field">
            where
            <input value={f.v.destination} onChange={(e) => f.set("destination", e.target.value)} />
          </label>
          <div className="row">
            <label className="field grow">
              from
              <input type="date" value={f.v.starts_on} onChange={(e) => f.set("starts_on", e.target.value)} />
            </label>
            <label className="field grow">
              to
              <input type="date" value={f.v.ends_on} onChange={(e) => f.set("ends_on", e.target.value)} />
            </label>
          </div>
          <label className="field">
            a soft target for spending (optional, never a limit)
            <input inputMode="decimal" value={f.v.soft_target} onChange={(e) => f.set("soft_target", e.target.value)} placeholder="$" />
          </label>
          <Err text={f.err} />
          <button className="button" disabled={!f.v.name.trim() || !f.v.starts_on || !f.v.ends_on}>
            add trip
          </button>
        </form>
      </Card>
    </Page>
  );
}

// ---- tax (S19.22) ----

type TaxSettings = { enabled: boolean; set_aside_bp: number; reminder_dates: string[]; notice: string };

export function Tax() {
  const res = useResource<{ settings: TaxSettings; upcoming: { date: string; label?: string }[] }>("/tax");
  const miles = useResource<{ items: { id: string; date: string; miles: number; purpose: string }[]; total_tenths: number }>(`/tax/mileage?year=${new Date().getFullYear()}`);
  const [local, setLocal] = useState<TaxSettings | null>(null);
  const f = useForm({ date: "", miles: "", purpose: "" });
  const toast = useToast();
  const s = local ?? res.data?.settings;
  return (
    <Page title="tax">
      <Async res={res}>
        {(d) => (
          <Card title="set aside for taxes">
            <p className="muted">{d.settings.notice || "this is a reminder and a rough estimate, not tax advice."}</p>
            {s && (
              <form
                className="stack"
                onSubmit={async (e) => {
                  e.preventDefault();
                  await put("/tax", s);
                  toast("saved");
                  setLocal(null);
                  bump();
                }}
              >
                <label className="check">
                  <input type="checkbox" checked={s.enabled} onChange={(e) => setLocal({ ...s, enabled: e.target.checked })} /> set money aside from self-employment income
                </label>
                <label className="field">
                  percent of last month's self-employment income
                  <input inputMode="decimal" value={String(s.set_aside_bp / 100)} onChange={(e) => setLocal({ ...s, set_aside_bp: Math.round((Number(e.target.value) || 0) * 100) })} />
                </label>
                {d.upcoming?.length > 0 && <p className="muted">coming up: {d.upcoming.map((u) => u.date).join(", ")}</p>}
                <button className="button button-primary">save</button>
              </form>
            )}
          </Card>
        )}
      </Async>
      <Async res={miles} empty={() => false}>
        {(m) => (
          <Card title="mileage this year">
            <p>{(m.total_tenths / 10).toFixed(1)} miles</p>
            <ul className="list">
              {m.items.slice(0, 10).map((x) => (
                <li key={x.id}>
                  <span className="grow">
                    {x.date} · {x.purpose}
                  </span>
                  {x.miles} mi
                  <button
                    className="button"
                    onClick={async () => {
                      await del(`/tax/mileage/${x.id}`);
                      bump();
                    }}
                  >
                    remove
                  </button>
                </li>
              ))}
            </ul>
            <form
              className="stack"
              onSubmit={async (e) => {
                e.preventDefault();
                f.setErr("");
                try {
                  await post("/tax/mileage", { date: f.v.date, miles_tenths: Math.round(Number(f.v.miles) * 10), purpose: f.v.purpose });
                  f.reset();
                  bump();
                } catch (x) {
                  f.setErr(errText(x));
                }
              }}
            >
              <div className="row">
                <label className="field grow">
                  date
                  <input type="date" value={f.v.date} onChange={(e) => f.set("date", e.target.value)} />
                </label>
                <label className="field grow">
                  miles
                  <input inputMode="decimal" value={f.v.miles} onChange={(e) => f.set("miles", e.target.value)} />
                </label>
              </div>
              <label className="field">
                what for
                <input value={f.v.purpose} onChange={(e) => f.set("purpose", e.target.value)} />
              </label>
              <Err text={f.err} />
              <button className="button" disabled={!f.v.date || !f.v.miles}>
                add miles
              </button>
            </form>
          </Card>
        )}
      </Async>
      <p className="muted">the year-end export by category and deductible tag is under your data.</p>
    </Page>
  );
}

// ---- soft targets (S19.23) ----

type Target = { id: string; scope: string; ref: string; period: string; amount: number; alert_pct: number; name: string; spent: number; pct: number; alert: boolean; suggested: number };

export function Targets() {
  const res = useResource<{ items: Target[] }>("/soft-targets");
  const cats = useResource<{ groups: { categories: { id: string; name: string }[] }[] }>("/categories");
  const f = useForm({ ref: "", amount: "" });
  return (
    <Page title="soft targets">
      <p className="muted">a target is a number to look at, not a limit. nothing is blocked and your plan does not change.</p>
      <Async res={res} empty={(d) => d.items.length === 0 && "no targets yet"}>
        {(d) => (
          <ul className="list stack-list">
            {d.items.map((t) => (
              <li key={t.id}>
                <div className="row">
                  <span className="grow">
                    {t.name || t.ref} <span className="muted">{t.period === "monthly" ? "a month" : "rolling 30 days"}</span>
                  </span>
                  <span>
                    <Money cents={t.spent} /> of <Money cents={t.amount} />
                  </span>
                  <button
                    className="button"
                    onClick={async () => {
                      await del(`/soft-targets/${t.id}`);
                      bump();
                    }}
                  >
                    remove
                  </button>
                </div>
                <progress max={100} value={Math.min(100, t.pct)} aria-label={`${t.pct}% of the target`} />
                {t.alert && <Status kind="warn">{t.pct}% of the target</Status>}
              </li>
            ))}
          </ul>
        )}
      </Async>
      <Card title="add a target">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            f.setErr("");
            try {
              await post("/soft-targets", { scope: "category", ref: f.v.ref, period: "monthly", amount: toCents(f.v.amount), alert_pct: 90 });
              f.reset();
              bump();
            } catch (x) {
              f.setErr(errText(x));
            }
          }}
        >
          <label className="field">
            for
            <select value={f.v.ref} onChange={(e) => f.set("ref", e.target.value)}>
              <option value="">choose a category</option>
              {cats.data?.groups.flatMap((g) => g.categories).map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            a month
            <input inputMode="decimal" value={f.v.amount} onChange={(e) => f.set("amount", e.target.value)} placeholder="$" />
          </label>
          <Err text={f.err} />
          <button className="button" disabled={!f.v.ref || !f.v.amount}>
            add target
          </button>
        </form>
      </Card>
    </Page>
  );
}
