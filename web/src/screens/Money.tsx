import { useEffect, useMemo, useState } from "react";
import { useResource } from "../data/useResource";
import { newKey, post, request } from "../data/client";
import { bump } from "../data/sync";
import { Async, Card, Empty, Money, Page, Status, useToast } from "../app/ui";
import { dollars } from "../shell/format";

type Home = { month: string };
type Pot = { month: string; uncategorized: number; allocated: number; unallocated: number; suggestions: { kind: string; label: string; amount: number; split?: { dest: string; amount: number }[] }[] };
type Goal = { id: string; name: string; target: number; monthly: number; derived_date: string | null; target_date: string | null; balance: number; paused: boolean; done: boolean; borrowed: boolean };
type Figures = { spend_left: number; per_day: number; uncategorized: number; plan: number; fixed: number; spend_base: number };
type Preview = { before: Figures; after: Figures; next_before: Figures; next_after: Figures };

/** Cents typed as dollars: "12.50" to 1250. Display input only; the server does the math. */
export function toCents(s: string): number {
  const n = Number(s.replace(/[^0-9.]/g, ""));
  return Number.isFinite(n) ? Math.round(n * 100) : 0;
}

export function Uncategorized() {
  const home = useResource<Home>("/home");
  const month = home.data?.month ?? null;
  const pot = useResource<Pot>(month ? `/months/${month}/pot` : null);
  const goals = useResource<{ items: Goal[] }>("/goals");
  const toast = useToast();
  const [amounts, setAmounts] = useState<Record<string, string>>({});
  const [permanent, setPermanent] = useState(false);
  const [preview, setPreview] = useState<Preview | null>(null);

  const dests = useMemo(() => [{ id: "spending", name: "spending" }, { id: "savings", name: "savings" }, { id: "ef", name: "emergency fund" }, ...(goals.data?.items ?? []).filter((g) => !g.done).map((g) => ({ id: "goal:" + g.id, name: g.name }))], [goals.data]);
  const items = dests.map((d) => ({ dest: d.id, amount: toCents(amounts[d.id] ?? ""), permanent })).filter((i) => i.amount > 0);
  const total = items.reduce((n, i) => n + i.amount, 0);

  // the consequence line comes from the server's preview, never from local math
  useEffect(() => {
    if (!month || items.length === 0) return setPreview(null);
    let live = true;
    const t = setTimeout(() => {
      request<Preview>("POST", "/preview", { month, allocations: items }, newKey())
        .then((p) => live && setPreview(p))
        .catch(() => live && setPreview(null));
    }, 300);
    return () => {
      live = false;
      clearTimeout(t);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [month, JSON.stringify(items)]);

  const apply = async () => {
    await post(`/months/${month}/allocations`, { items });
    setAmounts({});
    toast("allocated");
    bump();
  };

  return (
    <Page title="uncategorized">
      <Async res={pot} empty={(p) => p.uncategorized === 0 && "nothing is uncategorized"}>
        {(p) => (
          <>
            <Card>
              <p>
                <b>
                  <Money cents={p.uncategorized} />
                </b>{" "}
                is not assigned to anything.
              </p>
              <p className="muted">sofar never spends it for you. if it stays here, it goes to savings when the month ends.</p>
            </Card>
            {p.suggestions.map((s) => (
              <Card key={s.kind} tone="quiet">
                <p>{s.label}</p>
                <button
                  className="button"
                  onClick={async () => {
                    const items = (s.split ?? []).map((x) => ({ dest: x.dest, amount: x.amount, permanent: s.kind === "make_permanent" }));
                    await post(`/months/${p.month}/allocations`, { items });
                    toast("done");
                    bump();
                  }}
                >
                  {s.kind === "make_permanent" ? "make it permanent" : "restore it"}
                </button>
              </Card>
            ))}
            <Card title="give it a job">
              <div className="stack">
                {dests.map((d) => (
                  <label className="field" key={d.id}>
                    {d.name}
                    <input inputMode="decimal" type="text" value={amounts[d.id] ?? ""} placeholder="0.00" onChange={(e) => setAmounts({ ...amounts, [d.id]: e.target.value })} />
                  </label>
                ))}
                <label className="check">
                  <input type="checkbox" checked={permanent} onChange={(e) => setPermanent(e.target.checked)} /> make it permanent, every month
                </label>
                {total > p.unallocated && (
                  <Status kind="warn">that is {dollars(total - p.unallocated)} more than is uncategorized. you can still do it.</Status>
                )}
                {preview && (
                  <p className="muted" aria-live="polite">
                    safe to spend goes from {dollars(preview.before.spend_left)} to {dollars(preview.after.spend_left)}. next month's plan goes from {dollars(preview.next_before.spend_left)} to {dollars(preview.next_after.spend_left)}.
                  </p>
                )}
                <button className="button button-primary" disabled={items.length === 0} onClick={apply}>
                  save
                </button>
              </div>
            </Card>
          </>
        )}
      </Async>
    </Page>
  );
}

type Over = { month: string; gross: number; covers: number; open: number; prompt: boolean; passive: boolean };

export function Cover() {
  const over = useResource<{ items: Over[] }>("/overspends");
  const goals = useResource<{ items: Goal[] }>("/goals");
  const toast = useToast();
  const [picked, setPicked] = useState<Record<string, string>>({});
  const sources = [{ id: "savings", name: "savings" }, { id: "ef", name: "emergency fund" }, { id: "next_month", name: "next month's spending" }, ...(goals.data?.items ?? []).filter((g) => !g.done).map((g) => ({ id: "goal:" + g.id, name: g.name }))];
  return (
    <Page title="cover">
      <Async res={over} empty={(o) => o.items.filter((i) => i.open > 0).length === 0 && "you are not over anywhere"}>
        {(o) =>
          o.items
            .filter((i) => i.open > 0)
            .map((i) => {
              const covers = sources.map((s) => ({ source: s.id, amount: toCents(picked[i.month + s.id] ?? "") })).filter((c) => c.amount > 0);
              return (
                <Card key={i.month} title={i.month} tone={i.prompt ? "warn" : undefined}>
                  <p>
                    you are over by <Money cents={i.open} />. where should it come from?
                  </p>
                  {i.passive && <p className="muted">this is an older month. it never nags, and you can resolve it any time.</p>}
                  {sources.map((s) => (
                    <label className="field" key={s.id}>
                      {s.name}
                      <input type="text" inputMode="decimal" placeholder="0.00" value={picked[i.month + s.id] ?? ""} onChange={(e) => setPicked({ ...picked, [i.month + s.id]: e.target.value })} />
                    </label>
                  ))}
                  <div className="row">
                    <button
                      className="text-button"
                      onClick={() => {
                        const first = sources[0];
                        setPicked({ ...picked, [i.month + first.id]: String(i.open / 100) });
                      }}
                    >
                      suggested: all from {sources[0].name}
                    </button>
                    <button
                      className="button button-primary"
                      disabled={covers.length === 0}
                      onClick={async () => {
                        await post(`/overspends/${i.month}/covers`, { covers });
                        toast("covered");
                        bump();
                      }}
                    >
                      cover it
                    </button>
                  </div>
                </Card>
              );
            })
        }
      </Async>
    </Page>
  );
}

type Check = { month: string; items: { label: string; kind: string; amount: number }[]; planned: number; verified: number; remaining: number };

export function MoneyScreen() {
  const goals = useResource<{ items: Goal[] }>("/goals");
  const ef = useResource<{ months: number; target: number; balance: number; line: number }>("/settings/ef");
  const check = useResource<Check>("/rollover/checklist");
  const toast = useToast();
  return (
    <Page title="money">
      <Card title="emergency fund">
        <Async res={ef}>
          {(e) => (
            <>
              <p>
                <Money cents={e.balance} /> of <Money cents={e.target} /> ({e.target > 0 ? Math.round((e.balance / e.target) * 100) : 0}%)
              </p>
              <div className="bar" role="progressbar" aria-valuenow={e.target > 0 ? Math.round((e.balance / e.target) * 100) : 0} aria-valuemin={0} aria-valuemax={100} aria-label="emergency fund">
                <i style={{ inlineSize: `${Math.min(100, e.target > 0 ? (e.balance / e.target) * 100 : 0)}%` }} />
              </div>
              <p className="muted">
                {e.months} months of essentials. putting <Money cents={e.line} /> a month toward it.
              </p>
            </>
          )}
        </Async>
      </Card>
      <Card title="goals">
        <Async res={goals} empty={(g) => g.items.length === 0 && "no goals yet"}>
          {(g) => (
            <ul className="list">
              {g.items.map((x) => (
                <li key={x.id}>
                  <div className="grow">
                    <b>{x.name}</b>
                    <div className="bar" role="progressbar" aria-valuenow={x.target > 0 ? Math.round((x.balance / x.target) * 100) : 0} aria-valuemin={0} aria-valuemax={100} aria-label={x.name}>
                      <i style={{ inlineSize: `${Math.min(100, x.target > 0 ? (x.balance / x.target) * 100 : 0)}%` }} />
                    </div>
                    <span className="muted">
                      <Money cents={x.balance} /> of <Money cents={x.target} />
                      {x.derived_date ? ` · about ${x.derived_date}` : x.target_date ? ` · by ${x.target_date}` : ""}
                      {x.borrowed ? " · borrowed from" : ""}
                    </span>
                  </div>
                  {x.done && <Status kind="ok">done</Status>}
                  {x.paused && <Status kind="warn">paused</Status>}
                </li>
              ))}
            </ul>
          )}
        </Async>
      </Card>
      <Card title="move it this month">
        <Async res={check} empty={(c) => c.items.length === 0 && "nothing to move"}>
          {(c) => (
            <>
              <ul className="list">
                {c.items.map((i) => (
                  <li key={i.label}>
                    <span>{i.label}</span>
                    <b>
                      <Money cents={i.amount} />
                    </b>
                  </li>
                ))}
              </ul>
              <p className="muted">
                <Money cents={c.verified} /> of <Money cents={c.planned} /> is verified by a matching transfer.
              </p>
              {c.remaining > 0 && (
                <button
                  className="button"
                  onClick={async () => {
                    await post(`/months/${c.month}/moved-it`, { amount: c.remaining });
                    toast("noted");
                    bump();
                  }}
                >
                  i moved it
                </button>
              )}
            </>
          )}
        </Async>
      </Card>
    </Page>
  );
}

export { Empty };
