import { useState } from "react";
import { ApiError, del, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, Status, useToast } from "../app/ui";
import { toCents } from "./Money";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");

type Account = { id: string; name: string; display_name: string; kind: string };
type Position = { symbol: string; shares_e6: number; market_value: number; cost_basis: number | null; price_e4: number | null; as_of: string; source: string; basis: number | null; gain: number | null; gain_bp: number | null; allocation_bp: number };
type Performance = { balance: number | null; balance_as_of: string | null; holdings_total: number; holdings_disagree: boolean; positions: Position[]; total_basis: number; total_gain: number; contributions: number; growth: number };

const shares = (e6: number) => (e6 / 1e6).toLocaleString(undefined, { maximumFractionDigits: 6 });

function Account({ id }: { id: string }) {
  const res = useResource<Performance>(`/accounts/${id}/holdings`);
  const toast = useToast();
  const [f, setF] = useState({ symbol: "", shares: "", value: "", basis: "" });
  const [err, setErr] = useState("");
  return (
    <>
      <Async res={res} empty={(p) => p.positions.length === 0 && "no holdings entered for this account"}>
        {(p) => (
          <Card title="what is in it">
            {p.holdings_disagree && <Status kind="warn">the holdings do not match the account balance{p.balance_as_of ? ` as of ${p.balance_as_of}` : ""}. they are shown separately and never added to it.</Status>}
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th scope="col">holding</th>
                    <th scope="col">shares</th>
                    <th scope="col">worth</th>
                    <th scope="col">gain</th>
                    <th scope="col">share of it</th>
                    <th scope="col">
                      <span className="sr-only">remove</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {p.positions.map((x) => (
                    <tr key={x.symbol}>
                      <th scope="row">{x.symbol}</th>
                      <td>{shares(x.shares_e6)}</td>
                      <td>
                        <Money cents={x.market_value} />
                      </td>
                      <td>{x.gain === null ? "-" : <Money cents={x.gain} sign />}</td>
                      <td>{(x.allocation_bp / 100).toFixed(1)}%</td>
                      <td>
                        <button
                          className="button"
                          aria-label={`remove ${x.symbol}`}
                          onClick={async () => {
                            await del(`/accounts/${id}/holdings/${encodeURIComponent(x.symbol)}`);
                            bump();
                          }}
                        >
                          remove
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="muted">
              put in {" "}
              <Money cents={p.contributions} /> and it grew by <Money cents={p.growth} sign />.
            </p>
          </Card>
        )}
      </Async>
      <Card title="add or update a holding">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              await put(`/accounts/${id}/holdings/${encodeURIComponent(f.symbol.trim().toUpperCase())}`, {
                shares_e6: Math.round(Number(f.shares) * 1e6),
                market_value: toCents(f.value),
                cost_basis: f.basis ? toCents(f.basis) : null,
                as_of: new Date().toISOString().slice(0, 10),
              });
              setF({ symbol: "", shares: "", value: "", basis: "" });
              toast("saved");
              bump();
            } catch (x) {
              setErr(errText(x));
            }
          }}
        >
          <div className="row">
            <label className="field grow">
              symbol
              <input value={f.symbol} onChange={(e) => setF({ ...f, symbol: e.target.value })} maxLength={20} />
            </label>
            <label className="field grow">
              shares
              <input inputMode="decimal" value={f.shares} onChange={(e) => setF({ ...f, shares: e.target.value })} />
            </label>
          </div>
          <div className="row">
            <label className="field grow">
              worth now
              <input inputMode="decimal" value={f.value} onChange={(e) => setF({ ...f, value: e.target.value })} placeholder="$" />
            </label>
            <label className="field grow">
              what you paid (optional)
              <input inputMode="decimal" value={f.basis} onChange={(e) => setF({ ...f, basis: e.target.value })} placeholder="$" />
            </label>
          </div>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <button className="button" disabled={!f.symbol.trim() || !f.shares || !f.value}>
            save
          </button>
        </form>
      </Card>
    </>
  );
}

export default function Holdings() {
  const accts = useResource<{ items: Account[] }>("/accounts");
  const [pick, setPick] = useState("");
  const list = (accts.data?.items ?? []).filter((a) => a.kind === "tracked" || a.kind === "balance_only");
  return (
    <Page title="investments">
      <p className="muted">what is held in an investment account, typed in by you. it is shown next to the balance and never added to it.</p>
      <Async res={accts} empty={() => list.length === 0 && "no tracked accounts yet"}>
        {() => (
          <label className="field">
            account
            <select value={pick} onChange={(e) => setPick(e.target.value)}>
              <option value="">choose</option>
              {list.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.display_name || a.name}
                </option>
              ))}
            </select>
          </label>
        )}
      </Async>
      {pick && <Account key={pick} id={pick} />}
    </Page>
  );
}
