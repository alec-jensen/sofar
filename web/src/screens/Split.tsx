import { useState } from "react";
import { ApiError, post, type CategoryGroup, type Txn } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { CATEGORY_LABEL, Money, useToast } from "../app/ui";
import { toCents } from "./Money";

type Suggestion = { suggestion: null | { merchant: string; evidence: string; parts: { amount: number; category_id: string }[] } };
type Part = { amount: string; category_id: string; note: string };

/**
 * Split one transaction into parts, each with its own category. The parts have to add up to the total exactly; the
 * server checks that too. Amounts are typed as positive dollars and take the transaction's sign.
 */
export default function Split({ txn, groups, onDone }: { txn: Txn; groups: CategoryGroup[]; onDone: () => void }) {
  const total = Math.abs(txn.amount);
  const sign = txn.amount < 0 ? -1 : 1;
  const sug = useResource<Suggestion>(`/transactions/${txn.id}/split-suggestion`);
  const toast = useToast();
  const [parts, setParts] = useState<Part[]>([
    { amount: "", category_id: "", note: "" },
    { amount: "", category_id: "", note: "" },
  ]);
  const [err, setErr] = useState("");
  const cats = groups.flatMap((g) => g.categories);
  const placed = parts.reduce((n, p) => n + toCents(p.amount), 0);
  const left = total - placed;
  const set = (i: number, k: keyof Part, v: string) => setParts(parts.map((p, j) => (j === i ? { ...p, [k]: v } : p)));
  const s = sug.data?.suggestion;
  return (
    <form
      className="stack"
      aria-label="split this transaction"
      onSubmit={async (e) => {
        e.preventDefault();
        setErr("");
        try {
          await post(`/transactions/${txn.id}/split`, { parts: parts.map((p) => ({ amount: sign * toCents(p.amount), category_id: p.category_id, note: p.note })) });
          toast("split");
          bump();
          onDone();
        } catch (x) {
          setErr(x instanceof ApiError ? x.message : "that did not save.");
        }
      }}
    >
      {s && (
        <div className="state">
          <p>you usually split {s.merchant}: {s.evidence}</p>
          <button
            type="button"
            className="button"
            onClick={() => setParts(s.parts.map((p) => ({ amount: (Math.abs(p.amount) / 100).toFixed(2), category_id: p.category_id, note: "" })))}
          >
            use that
          </button>
        </div>
      )}
      {parts.map((p, i) => (
        <div className="row" key={i}>
          <label className="field grow">
            part {i + 1}
            <input inputMode="decimal" value={p.amount} onChange={(e) => set(i, "amount", e.target.value)} placeholder="$" />
          </label>
          <label className="field grow">
            category
            <select value={p.category_id} onChange={(e) => set(i, "category_id", e.target.value)}>
              <option value="">choose</option>
              {cats.map((c) => (
                <option key={c.id} value={c.id}>
                  {CATEGORY_LABEL(c.id, groups)}
                </option>
              ))}
            </select>
          </label>
        </div>
      ))}
      <div className="row">
        <button type="button" className="button" onClick={() => setParts([...parts, { amount: "", category_id: "", note: "" }])}>
          add a part
        </button>
        <span aria-live="polite">
          {left === 0 ? "it adds up" : left > 0 ? <>still to place: <Money cents={left} exact /></> : <>over by <Money cents={-left} exact /></>}
        </span>
      </div>
      {err && (
        <p className="state state-error" role="alert">
          {err}
        </p>
      )}
      <button className="button button-primary" disabled={left !== 0 || parts.some((p) => !p.category_id || !toCents(p.amount))}>
        save the split
      </button>
    </form>
  );
}
