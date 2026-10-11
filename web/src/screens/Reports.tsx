import { useState } from "react";
import { ApiError, del, post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, useToast } from "../app/ui";

type Spec = { metric: string; group_by: string; from: string; to: string; query: string; limit: number };
type Saved = { id: string; name: string; spec: Spec };
type Row = { key: string; label: string; total: number; series: number[] };
type Result = { months: string[]; rows: Row[]; total: number; income: number; spent: number; saved: number; warnings: string[] };
type PlanMonth = { month: string; plan: number; fixed: number; spend_base: number; pot: number; overcommitted: number; income: number };

const METRICS: [string, string][] = [["spend", "what went out"], ["income", "what came in"], ["net", "in minus out"], ["saved", "what was saved"], ["count", "how many"]];
const GROUPS: [string, string][] = [["category", "category"], ["group", "group"], ["bucket", "bucket"], ["merchant", "merchant"], ["tag", "tag"], ["account", "account"], ["month", "month"], ["none", "all together"]];

function query(s: Spec) {
  const q = new URLSearchParams({ metric: s.metric, group_by: s.group_by });
  if (s.from) q.set("from", s.from);
  if (s.to) q.set("to", s.to);
  if (s.query) q.set("q", s.query);
  if (s.limit) q.set("limit", String(s.limit));
  return q.toString();
}

function Runner() {
  const presets = useResource<{ items: Saved[] }>("/reports/presets");
  const saved = useResource<{ items: Saved[] }>("/reports/saved");
  const toast = useToast();
  const [spec, setSpec] = useState<Spec>({ metric: "spend", group_by: "category", from: "", to: "", query: "", limit: 12 });
  const [run, setRun] = useState<Spec | null>(null);
  const [name, setName] = useState("");
  const [err, setErr] = useState("");
  const result = useResource<Result>(run ? `/reports/run?${query(run)}` : null);
  const set = <K extends keyof Spec>(k: K, v: Spec[K]) => setSpec({ ...spec, [k]: v });
  const max = Math.max(1, ...(result.data?.rows.map((r) => Math.abs(r.total)) ?? [1]));
  return (
    <>
      <Card title="make a report">
        <form
          className="stack"
          onSubmit={(e) => {
            e.preventDefault();
            setRun(spec);
          }}
        >
          <label className="field">
            start from
            <select
              value=""
              onChange={(e) => {
                const p = [...(presets.data?.items ?? []), ...(saved.data?.items ?? [])].find((x) => x.id === e.target.value);
                if (p) setSpec({ ...spec, ...p.spec });
              }}
            >
              <option value="">a standard report or one you saved</option>
              {(presets.data?.items ?? []).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
              {(saved.data?.items ?? []).map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} (saved)
                </option>
              ))}
            </select>
          </label>
          <div className="row">
            <label className="field grow">
              show
              <select value={spec.metric} onChange={(e) => set("metric", e.target.value)}>
                {METRICS.map(([v, l]) => (
                  <option key={v} value={v}>
                    {l}
                  </option>
                ))}
              </select>
            </label>
            <label className="field grow">
              by
              <select value={spec.group_by} onChange={(e) => set("group_by", e.target.value)}>
                {GROUPS.map(([v, l]) => (
                  <option key={v} value={v}>
                    {l}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="row">
            <label className="field grow">
              from
              <input type="month" value={spec.from} onChange={(e) => set("from", e.target.value)} />
            </label>
            <label className="field grow">
              to
              <input type="month" value={spec.to} onChange={(e) => set("to", e.target.value)} />
            </label>
          </div>
          <label className="field">
            only these (the same words as search, optional)
            <input value={spec.query} onChange={(e) => set("query", e.target.value)} placeholder="tag:trip amount:>50" />
          </label>
          <button className="button button-primary">show it</button>
        </form>
      </Card>
      {run && (
        <Async res={result} empty={(r) => r.rows.length === 0 && "nothing matches that"}>
          {(r) => (
            <Card title="result">
              {r.warnings?.map((w) => (
                <p className="state" key={w}>
                  {w}
                </p>
              ))}
              <p>
                total <Money cents={r.total} /> · came in <Money cents={r.income} /> · went out <Money cents={r.spent} />
              </p>
              <ul className="list stack-list">
                {r.rows.map((x) => (
                  <li key={x.key}>
                    <div className="row">
                      <span className="grow">{x.label}</span>
                      <Money cents={x.total} />
                    </div>
                    <div className="bar" aria-hidden="true">
                      <span style={{ inlineSize: `${Math.round((Math.abs(x.total) / max) * 100)}%` }} />
                    </div>
                  </li>
                ))}
              </ul>
              <div className="row">
                <a className="button" href={`/api/v1/reports/run?${query(run)}&format=csv`}>
                  download as csv
                </a>
              </div>
              <form
                className="row"
                onSubmit={async (e) => {
                  e.preventDefault();
                  setErr("");
                  try {
                    await post("/reports/saved", { name, spec: run });
                    setName("");
                    toast("saved");
                    bump();
                  } catch (x) {
                    setErr(x instanceof ApiError ? x.message : "that did not save.");
                  }
                }}
              >
                <label className="field grow">
                  save this report as
                  <input value={name} onChange={(e) => setName(e.target.value)} />
                </label>
                <button className="button" disabled={!name.trim()}>
                  save
                </button>
              </form>
              {err && (
                <p className="state state-error" role="alert">
                  {err}
                </p>
              )}
            </Card>
          )}
        </Async>
      )}
      <Async res={saved} empty={(d) => d.items.length === 0 && false}>
        {(d) =>
          d.items.length > 0 ? (
            <Card title="saved reports">
              <ul className="list">
                {d.items.map((s) => (
                  <li key={s.id}>
                    <button className="text-button grow" style={{ textAlign: "start" }} onClick={() => (setSpec(s.spec), setRun(s.spec))}>
                      {s.name}
                    </button>
                    <button
                      className="button"
                      onClick={async () => {
                        await del(`/reports/saved/${s.id}`);
                        bump();
                      }}
                    >
                      remove
                    </button>
                  </li>
                ))}
              </ul>
            </Card>
          ) : null
        }
      </Async>
    </>
  );
}

function PlanHistory() {
  const res = useResource<{ months: PlanMonth[] }>("/reports/plan-history");
  return (
    <Card title="your plan, month by month">
      <p className="muted">each month's plan is the month before's income. these are the numbers as they were worked out.</p>
      <Async res={res} empty={(d) => d.months.length === 0 && "nothing yet"}>
        {(d) => (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th scope="col">month</th>
                  <th scope="col">plan</th>
                  <th scope="col">fixed</th>
                  <th scope="col">for spending</th>
                  <th scope="col">uncategorized</th>
                </tr>
              </thead>
              <tbody>
                {d.months.map((m) => (
                  <tr key={m.month}>
                    <th scope="row">{m.month}</th>
                    <td>
                      <Money cents={m.plan} />
                    </td>
                    <td>
                      <Money cents={m.fixed} />
                    </td>
                    <td>
                      <Money cents={m.spend_base} />
                    </td>
                    <td>
                      <Money cents={m.pot} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Async>
    </Card>
  );
}

export default function Reports() {
  return (
    <Page title="reports">
      <Runner />
      <PlanHistory />
    </Page>
  );
}
