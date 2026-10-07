import { useState } from "react";
import { useResource } from "../data/useResource";
import { patch, post } from "../data/client";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, Sheet, Status, useToast } from "../app/ui";

type Receivable = { id: string; counterparty_id: string | null; expense_id: string; amount: number; received: number; status: string; overdue: boolean; age_days: number; netted_now: boolean; expected_by: string | null };
type Held = { txn_id: string; state: string; amount: number; description: string; grace_until: string; declared: boolean; suggestions: number };
type Owed = { receivables: Receivable[]; held: Held[]; alerts: { receivable_id: string; age_days: number; threshold: number }[] };
type Counterparty = { id: string; name: string; policy: string; aliases: string[]; profile: { paybacks: number; median_lag_days: number; median_share: number; reliability: number; mixed: boolean } | null };
type Candidates = { decision: string; reason: string; options: { expense_id: string; amount: number; confidence: number; why: string[]; weak: boolean; over: boolean; group: number }[] };

const STATUS: Record<string, string> = { expected: "expected", partially_received: "part paid", received: "paid", written_off: "written off" };

function Picker({ payment, onClose }: { payment: Held | null; onClose: () => void }) {
  const cands = useResource<Candidates>(payment ? `/payments/${payment.txn_id}/candidates` : null);
  const toast = useToast();
  return (
    <Sheet title="what was this for?" open={!!payment} onClose={onClose}>
      <Async res={cands}>
        {(c) => (
          <div className="stack">
            <p className="muted">{c.reason}</p>
            {c.options.filter((o) => !o.over).length === 0 && <p>no expense fits yet. it stays here until the charge shows up.</p>}
            <ul className="list">
              {c.options
                .filter((o) => !o.over)
                .slice(0, 6)
                .map((o) => (
                  <li key={o.expense_id + o.group}>
                    <div className="grow">
                      <b>
                        <Money cents={o.amount} /> {o.weak ? "· weak match" : `· ${Math.round(o.confidence * 100)}%`}
                      </b>
                      <p className="muted">{o.why.join(", ") || "amount and date only"}</p>
                    </div>
                    <button
                      className="button"
                      onClick={async () => {
                        await post("/links", { payment_id: payment!.txn_id, expense_id: o.expense_id, amount: o.amount });
                        toast("linked. it nets in that expense's month.");
                        bump();
                        onClose();
                      }}
                    >
                      link
                    </button>
                  </li>
                ))}
            </ul>
          </div>
        )}
      </Async>
    </Sheet>
  );
}

export default function OwedScreen() {
  const owed = useResource<Owed>("/owed");
  const people = useResource<{ items: Counterparty[] }>("/counterparties");
  const toast = useToast();
  const [pick, setPick] = useState<Held | null>(null);
  const name = (id: string | null) => people.data?.items.find((p) => p.id === id)?.name ?? "someone";
  return (
    <Page title="owed to you">
      <Async res={owed} empty={(o) => o.receivables.length === 0 && o.held.length === 0 && "nobody owes you anything"}>
        {(o) => (
          <>
            {o.held.length > 0 && (
              <Card title="waiting for the charge">
                <ul className="list">
                  {o.held.map((h) => (
                    <li key={h.txn_id}>
                      <div className="grow">
                        <b>
                          <Money cents={h.amount} /> came in
                        </b>
                        <p className="muted">{h.state === "awaiting_expense" ? "waiting for the matching expense to post" : "what was it for?"}</p>
                      </div>
                      <button className="button" onClick={() => setPick(h)}>
                        {h.suggestions > 0 ? "see matches" : "choose"}
                      </button>
                    </li>
                  ))}
                </ul>
              </Card>
            )}
            <Card title="owed to you">
              <ul className="list">
                {o.receivables.map((r) => (
                  <li key={r.id}>
                    <div className="grow">
                      <b>
                        {name(r.counterparty_id)} · <Money cents={r.amount - r.received} />
                      </b>
                      <p className="muted">
                        {STATUS[r.status] ?? r.status} · {r.age_days} days{r.netted_now ? " · counted as paid" : ""}
                      </p>
                    </div>
                    {r.overdue && <Status kind="warn">overdue</Status>}
                    {(r.status === "expected" || r.status === "partially_received") && (
                      <>
                        <button
                          className="text-button"
                          onClick={async () => {
                            await post(`/receivables/${r.id}/received`, { cash: { date: new Date().toISOString().slice(0, 10) } });
                            toast("marked as paid in cash");
                            bump();
                          }}
                        >
                          paid me
                        </button>
                        <button
                          className="text-button"
                          onClick={async () => {
                            const w = await post<{ event_id: number }>(`/receivables/${r.id}/write-off`, {});
                            bump();
                            toast("written off", async () => {
                              await post(`/events/${w.event_id}/undo`, {});
                              bump();
                            });
                          }}
                        >
                          write off
                        </button>
                      </>
                    )}
                  </li>
                ))}
              </ul>
            </Card>
          </>
        )}
      </Async>
      <Card title="people">
        <Async res={people} empty={(p) => p.items.length === 0 && "no one yet. people appear when you link a payback."}>
          {(p) => (
            <ul className="list">
              {p.items.map((c) => (
                <li key={c.id}>
                  <div className="grow">
                    <b>{c.name}</b>
                    <p className="muted">
                      {c.profile ? `${c.profile.paybacks} paybacks, about ${Math.round(c.profile.median_share * 100)}%, usually ${c.profile.median_lag_days} days` : "no history yet"}
                      {c.profile?.mixed ? " · sends other money too, so always asks" : ""}
                    </p>
                  </div>
                  <select
                    aria-label={`how to treat deposits from ${c.name}`}
                    value={c.policy}
                    onChange={async (e) => {
                      await patch(`/counterparties/${c.id}`, { policy: e.target.value });
                      bump();
                    }}
                  >
                    <option value="ask">ask each time</option>
                    <option value="always_reimbursement">always a payback</option>
                    <option value="never">never a payback</option>
                  </select>
                </li>
              ))}
            </ul>
          )}
        </Async>
      </Card>
      <Picker payment={pick} onClose={() => setPick(null)} />
    </Page>
  );
}

