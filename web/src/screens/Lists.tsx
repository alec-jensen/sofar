import { useMemo, useState } from "react";
import { useResource } from "../data/useResource";
import { post, patch, del, type CategoryGroup, type Txn } from "../data/client";
import { bump } from "../data/sync";
import Split from "./Split";
import { Async, CATEGORY_LABEL, Card, Chip, Empty, Money, Page, Sheet, Status, useToast } from "../app/ui";

// ---- bills and subscriptions ----

type Item = { id: string; kind: string; name: string; amount: number; variable: boolean; next_date: string | null; ended_on: string | null; installments_total: number };
type Candidate = { key: string; name: string; kind: string; amount: number; occurrences: number; next_date: string; after_one: boolean };
type Signal = { item_id: string; name: string; kind: string; amount: number; on: string | null };
type Recurring = { items: Item[]; candidates: Candidate[]; signals: Signal[] };

const SIGNAL_TEXT: Record<string, string> = { missing: "has not shown up yet", still_active: "may have stopped", price_change: "the price changed" };

export function Bills() {
  const res = useResource<Recurring>("/recurring");
  const toast = useToast();
  return (
    <Page title="bills and subscriptions">
      <Async res={res} empty={(r) => r.items.length === 0 && r.candidates.length === 0 && "no bills yet. sofar will ask when it sees one repeat."}>
        {(r) => (
          <>
            {r.candidates.length > 0 && (
              <Card title="looks recurring" tone="quiet">
                <ul className="list">
                  {r.candidates.map((c) => (
                    <li key={c.key}>
                      <div className="grow">
                        <b>{c.name}</b>
                        <p className="muted">
                          <Money cents={c.amount} /> · seen {c.occurrences} times · next about {c.next_date}
                        </p>
                      </div>
                      <button
                        className="button"
                        onClick={async () => {
                          await post("/recurring/candidates/confirm", { key: c.key, kind: c.kind });
                          toast(`${c.name} added`);
                          bump();
                        }}
                      >
                        yes
                      </button>
                      <button
                        className="text-button"
                        onClick={async () => {
                          await post("/recurring/candidates/dismiss", { key: c.key, direction: c.kind === "income" ? "in" : "out" });
                          bump();
                        }}
                      >
                        not recurring
                      </button>
                    </li>
                  ))}
                </ul>
              </Card>
            )}
            {r.signals.length > 0 && (
              <Card title="worth a look" tone="warn">
                <ul className="list">
                  {r.signals.map((s) => (
                    <li key={s.item_id + s.kind}>
                      {s.name} {SIGNAL_TEXT[s.kind] ?? s.kind}
                    </li>
                  ))}
                </ul>
              </Card>
            )}
            {(["bill", "subscription", "income", "payment_plan"] as const).map((kind) => {
              const rows = r.items.filter((i) => i.kind === kind && !i.ended_on);
              if (rows.length === 0) return null;
              return (
                <Card key={kind} title={kind === "payment_plan" ? "payment plans" : kind === "income" ? "income" : kind + "s"}>
                  <ul className="list">
                    {rows.map((i) => (
                      <li key={i.id}>
                        <div className="grow">
                          <b>{i.name}</b>
                          <p className="muted">
                            {i.variable ? "varies · " : ""}
                            {i.next_date ? `next ${i.next_date}` : "no date yet"}
                            {i.installments_total ? ` · ${i.installments_total} payments` : ""}
                          </p>
                        </div>
                        <b>
                          <Money cents={i.amount} />
                        </b>
                        <button
                          className="text-button"
                          onClick={async () => {
                            const e = await post<{ event_id: number }>(`/recurring/${i.id}/end`, {});
                            bump();
                            toast(`${i.name} ended`, async () => {
                              await post(`/events/${e.event_id}/undo`, {});
                              bump();
                            });
                          }}
                        >
                          end
                        </button>
                      </li>
                    ))}
                  </ul>
                </Card>
              );
            })}
          </>
        )}
      </Async>
    </Page>
  );
}

// ---- accounts and data health ----

type Account = { id: string; name: string; display_name: string; institution: string; mask: string; kind: string; active: boolean };
type Conn = { id: string; status: string; last_ok_at: string | null; last_error: string; stale: boolean; needs_reclaim: boolean; backfill_in_progress: boolean; requests_remaining: number; next_manual_sync: string | null; manual_used_today: number; manual_cap: number };

const KINDS = [
  { id: "budget", label: "counts in the plan" },
  { id: "tracked", label: "tracked only" },
  { id: "balance_only", label: "balance only" },
];

export function Accounts() {
  const accts = useResource<{ items: Account[] }>("/accounts");
  const conns = useResource<{ items: Conn[] }>("/connections");
  const toast = useToast();
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState("");
  return (
    <Page title="accounts">
      <Card title="bank connection">
        <Async res={conns} empty={(c) => c.items.length === 0 && false}>
          {(c) =>
            c.items.length === 0 ? (
              <p className="muted">not connected yet.</p>
            ) : (
              <>
                {c.items.map((x) => (
                  <div key={x.id} className="stack">
                    <p>
                      {x.status === "ok" ? <Status kind="ok">connected</Status> : <Status kind="bad">{x.needs_reclaim ? "needs to be connected again" : x.status}</Status>}
                      {x.stale && <Status kind="warn"> data is stale</Status>}
                    </p>
                    <p className="muted">
                      last good sync {x.last_ok_at ? new Date(x.last_ok_at).toLocaleString() : "never"}. {x.backfill_in_progress ? "older history is still arriving. " : ""}
                      {x.requests_remaining} requests left today.
                    </p>
                    {x.last_error && <p className="state state-error">{x.last_error}</p>}
                    <div className="row">
                      <button
                        className="button"
                        disabled={!!x.next_manual_sync}
                        onClick={async () => {
                          setBusy(true);
                          try {
                            await post("/sync", {});
                            toast("synced");
                          } catch (e) {
                            toast((e as Error).message);
                          } finally {
                            setBusy(false);
                            bump();
                          }
                        }}
                      >
                        {busy ? "syncing…" : x.next_manual_sync ? `next sync ${new Date(x.next_manual_sync).toLocaleTimeString()}` : "sync now"}
                      </button>
                      <button
                        className="text-button"
                        onClick={async () => {
                          await del(`/connections/${x.id}`);
                          toast("disconnected. your history is kept.");
                          bump();
                        }}
                      >
                        disconnect
                      </button>
                    </div>
                  </div>
                ))}
              </>
            )
          }
        </Async>
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setMsg("");
            try {
              await post("/connections/simplefin/claim", { token });
              setToken("");
              toast("connected");
              bump();
            } catch (err) {
              setMsg((err as Error).message);
            }
          }}
        >
          <label className="field">
            setup token from simplefin
            <input type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} />
          </label>
          {msg && (
            <p className="state state-error" role="alert">
              {msg}
            </p>
          )}
          <button className="button button-primary" disabled={!token}>
            connect
          </button>
        </form>
      </Card>
      <Card title="accounts">
        <Async res={accts} empty={(a) => a.items.length === 0 && "no accounts yet"}>
          {(a) => (
            <ul className="list">
              {a.items.map((x) => (
                <li key={x.id}>
                  <div className="grow">
                    <b>{x.display_name || x.name}</b>
                    <p className="muted">
                      {x.institution} {x.mask && `· ${x.mask}`}
                    </p>
                  </div>
                  <select
                    aria-label={`what ${x.display_name || x.name} is`}
                    value={x.kind}
                    onChange={async (e) => {
                      await patch(`/accounts/${x.id}`, { kind: e.target.value });
                      bump();
                    }}
                  >
                    {KINDS.map((k) => (
                      <option key={k.id} value={k.id}>
                        {k.label}
                      </option>
                    ))}
                  </select>
                </li>
              ))}
            </ul>
          )}
        </Async>
      </Card>
    </Page>
  );
}

// ---- rules and learning ----

type Rule = { id: string; name: string; layer: string; conditions: { field?: string; op: string; value?: unknown }; actions: { category?: string; hide?: boolean }; enabled: boolean; provenance: string };
type Preview = { matches: number; changes: number; changes_reviewed: number };
type Accuracy = { total: number; accepted: number; first_pass: number; trend: { week: string; n: number; accepted: number }[]; worst_merchants: { merchant: string; n: number; wrong: number }[] };
type Health = { items: { rule_id: string; name: string; matches: number; issues: string[] }[] };

export function Rules() {
  const rules = useResource<{ items: Rule[] }>("/rules");
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const acc = useResource<Accuracy>("/categorization/accuracy");
  const health = useResource<Health>("/rules/health");
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [merchant, setMerchant] = useState("");
  const [category, setCategory] = useState("");
  const [preview, setPreview] = useState<Preview | null>(null);
  const groups = cats.data?.groups ?? [];
  const draft = useMemo(() => ({ name: merchant, conditions: { op: "contains", field: "merchant", value: merchant.toLowerCase() }, actions: { category } }), [merchant, category]);
  const issues = new Map((health.data?.items ?? []).map((h) => [h.rule_id, h.issues]));

  return (
    <Page title="rules and learning">
      <Card title="how well sofar guesses">
        <Async res={acc} empty={(a) => a.total === 0 && "no reviews yet to measure"}>
          {(a) => (
            <>
              <p>
                {Math.round(a.first_pass * 100)}% of suggestions were accepted unchanged ({a.accepted} of {a.total}).
              </p>
              {a.worst_merchants.length > 0 && <p className="muted">hardest: {a.worst_merchants.slice(0, 3).map((m) => m.merchant).join(", ")}</p>}
            </>
          )}
        </Async>
      </Card>
      <Card title="your rules">
        <Async res={rules} empty={(r) => r.items.length === 0 && "no rules yet. sofar learns them from your reviews."}>
          {(r) => (
            <ul className="list">
              {r.items.map((x) => (
                <li key={x.id}>
                  <div className="grow">
                    <b>{x.name}</b>
                    <p className="muted">
                      {x.layer} · {x.actions.hide ? "hides" : `sets ${CATEGORY_LABEL(x.actions.category, groups)}`}
                      {(issues.get(x.id) ?? []).length > 0 ? ` · ${(issues.get(x.id) ?? []).join(", ").replace(/_/g, " ")}` : ""}
                    </p>
                  </div>
                  <label className="check">
                    <input
                      type="checkbox"
                      checked={x.enabled}
                      aria-label={`${x.name} is on`}
                      onChange={async (e) => {
                        await post(`/rules/${x.id}/enabled`, { enabled: e.target.checked });
                        bump();
                      }}
                    />
                    on
                  </label>
                  <button
                    className="text-button"
                    onClick={async () => {
                      await del(`/rules/${x.id}`);
                      toast(`${x.name} removed`);
                      bump();
                    }}
                  >
                    remove
                  </button>
                </li>
              ))}
            </ul>
          )}
        </Async>
        <button className="button" onClick={() => setOpen(true)}>
          add a rule
        </button>
      </Card>
      <Sheet title="add a rule" open={open} onClose={() => setOpen(false)}>
        <div className="stack">
          <label className="field">
            when the merchant contains
            <input type="text" value={merchant} onChange={(e) => setMerchant(e.target.value)} />
          </label>
          <label className="field">
            set the category to
            <select value={category} onChange={(e) => setCategory(e.target.value)}>
              <option value="">choose…</option>
              {groups.map((g) => (
                <optgroup key={g.id} label={g.name}>
                  {g.categories.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
          </label>
          <button
            className="button"
            disabled={!merchant || !category}
            onClick={async () => setPreview(await post<Preview>("/rules/preview", draft))}
          >
            preview
          </button>
          {preview && (
            <p aria-live="polite">
              it matches {preview.matches} existing transactions and would change {preview.changes}
              {preview.changes_reviewed > 0 ? `, ${preview.changes_reviewed} already reviewed` : ""}. nothing changes until you apply it.
            </p>
          )}
          <div className="row">
            <button
              className="button button-primary"
              disabled={!merchant || !category}
              onClick={async () => {
                await post("/rules", draft);
                setOpen(false);
                setMerchant("");
                setCategory("");
                setPreview(null);
                toast("rule added. it applies to new and unreviewed transactions.");
                bump();
              }}
            >
              add
            </button>
            {preview && preview.changes > 0 && (
              <button
                className="button"
                onClick={async () => {
                  const r = await post<{ event_id: number; changed: number }>("/rules/apply-to-past", draft);
                  setOpen(false);
                  bump();
                  toast(`changed ${r.changed} past transactions`, async () => {
                    await post(`/events/${r.event_id}/undo`, {});
                    bump();
                  });
                }}
              >
                add and apply to the past
              </button>
            )}
          </div>
        </div>
      </Sheet>
    </Page>
  );
}

// ---- activity: search and detail ----

type TxnList = { items: Txn[] };

export function Activity() {
  const [month, setMonth] = useState(() => new Date().toISOString().slice(0, 7));
  const list = useResource<TxnList>(`/transactions?month=${month}`);
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const [q, setQ] = useState("");
  const [open, setOpen] = useState<Txn | null>(null);
  const groups = cats.data?.groups ?? [];
  const shown = (list.data?.items ?? []).filter((t) => !q || (t.description + " " + t.payee + " " + t.note).toLowerCase().includes(q.toLowerCase()));
  const shift = (n: number) => {
    const [y, m] = month.split("-").map(Number);
    const d = new Date(Date.UTC(y, m - 1 + n, 1));
    setMonth(d.toISOString().slice(0, 7));
  };
  return (
    <Page title="activity">
      <div className="row">
        <button className="button" onClick={() => shift(-1)} aria-label="earlier month">
          ‹
        </button>
        <b>{month}</b>
        <button className="button" onClick={() => shift(1)} aria-label="later month">
          ›
        </button>
      </div>
      <input type="search" placeholder="search" aria-label="search transactions" value={q} onChange={(e) => setQ(e.target.value)} />
      <Async res={list} empty={() => shown.length === 0 && "no transactions found"}>
        {() => (
          <ul className="list">
            {shown.map((t) => (
              <li key={t.id}>
                <button className="text-button grow" style={{ textAlign: "start" }} onClick={() => setOpen(t)}>
                  <b>{t.payee || t.description}</b>
                  <span className="muted">
                    {" "}
                    {t.date} · {CATEGORY_LABEL(t.category_id, groups)}
                    {t.reviewed ? "" : " · to review"}
                    {t.pending ? " · pending" : ""}
                  </span>
                </button>
                <b>
                  <Money cents={t.amount} exact />
                </b>
              </li>
            ))}
          </ul>
        )}
      </Async>
      <Detail txn={open} groups={groups} onClose={() => setOpen(null)} />
    </Page>
  );
}

type Debug = { category: string | null; steps: { name: string; matched: boolean; reason: string; skipped: string; won: string[] }[] };

function Detail({ txn, groups, onClose }: { txn: Txn | null; groups: CategoryGroup[]; onClose: () => void }) {
  const [splitting, setSplitting] = useState(false);
  const dbg = useResource<Debug>(txn ? `/debug/rules/${txn.id}` : null);
  return (
    <Sheet title={txn ? txn.payee || txn.description : ""} open={!!txn} onClose={onClose}>
      {txn && (
        <div className="stack">
          <dl className="kv">
            <dt>amount</dt>
            <dd>
              <Money cents={txn.amount} exact />
            </dd>
            <dt>date</dt>
            <dd>{txn.date}</dd>
            <dt>category</dt>
            <dd>{CATEGORY_LABEL(txn.category_id, groups)}</dd>
            <dt>month</dt>
            <dd>{txn.month}</dd>
          </dl>
          {txn.note && <p>{txn.note}</p>}
          {!txn.pending && (splitting ? <Split txn={txn} groups={groups} onDone={() => { setSplitting(false); onClose(); }} /> : <button className="button" onClick={() => setSplitting(true)}>split this</button>)}
          <details>
            <summary>why it was categorized this way</summary>
            <Async res={dbg}>
              {(d) => (
                <ul className="list">
                  {d.steps
                    .filter((s) => s.matched)
                    .map((s) => (
                      <li key={s.name}>
                        {s.name}: {s.reason} {s.won.length ? `(set ${s.won.join(", ")})` : ""}
                      </li>
                    ))}
                  {d.steps.filter((s) => s.matched).length === 0 && <li>no rule matched. it came from your review.</li>}
                </ul>
              )}
            </Async>
          </details>
        </div>
      )}
    </Sheet>
  );
}

export { Chip, Empty };
