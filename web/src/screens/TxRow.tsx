import { MoreHorizontal } from "lucide-react";
import type { Txn } from "../data/client";
import { CATEGORY_LABEL, Money } from "../app/ui";

type Groups = { categories: { id: string; name: string }[] }[];

export const dateLabel = (date: string) => new Date(date + "T12:00:00").toLocaleDateString("en-US", { month: "short", day: "numeric" }).toLowerCase();

/** The round initial the old app put in front of every merchant. */
export function Merchant({ name }: { name: string }) {
  const n = name.trim();
  return (
    <span aria-hidden="true" className="merchant-icon">
      {n.charAt(0).toLowerCase() || "?"}
    </span>
  );
}

/**
 * What to call a transaction. The bank feed's payee is a guess, and for a stock trade it names the company whose
 * shares moved ("McDonald's"), so trades are titled with what the bank wrote.
 */
export function txnName(t: { payee?: string; description: string }) {
  if (/^\s*(you\s+(bought|sold)|reinvestment)\b/i.test(t.description)) return t.description.replace(/\s*\(cash\)\s*$/i, "").toLowerCase();
  return t.payee || t.description;
}

/** One transaction in the old history row: icon, name with its account line, category pill, amount. */
export function TxRow({ t, groups, onOpen }: { t: Txn; groups: Groups; onOpen?: (t: Txn) => void }) {
  const name = txnName(t);
  const status = t.pending ? "processing at the bank" : t.reviewed ? "" : "needs review";
  const label = t.pending ? "processing" : !t.reviewed ? "needs review" : CATEGORY_LABEL(t.category_id, groups);
  const inflow = t.amount > 0;
  return (
    <div className="history-item">
      <div
        className="transaction-row"
        role="button"
        tabIndex={0}
        onClick={() => onOpen?.(t)}
        onKeyDown={(e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            onOpen?.(t);
          }
        }}
      >
        <Merchant name={name} />
        <div className="transaction-name">
          <strong>{name}</strong>
          <span>
            {status || CATEGORY_LABEL(t.category_id, groups)} <span className="mobile-date">· {dateLabel(t.date)}</span>
          </span>
        </div>
        <span className="tx-date">{dateLabel(t.date)}</span>
        <span className={`pill ${t.pending || !t.reviewed ? "pending" : inflow ? "income" : "spending"}`}>{label}</span>
        <strong className={`tx-amount ${inflow ? "positive" : ""}`}>
          <Money cents={t.amount} exact />
        </strong>
        {onOpen && (
          <span className="icon-button tx-more" aria-hidden="true">
            <MoreHorizontal size={18} />
          </span>
        )}
      </div>
    </div>
  );
}
