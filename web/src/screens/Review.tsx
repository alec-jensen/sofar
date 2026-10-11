import { PLAY } from "../play/copy";
import { Celebrate } from "../play/Celebrate";
import { useEffect, useMemo, useRef, useState } from "react";
import { Check, Pencil } from "lucide-react";
import { useSwipeCard } from "../useSwipeCard";
import { useResource } from "../data/useResource";
import { newKey, post, type CategoryGroup, type QueueItem } from "../data/client";
import { bump } from "../data/sync";
import { Async, CATEGORY_LABEL, Chip, Empty, Money, Sheet, useToast } from "../app/ui";
import { useDecisions } from "./reviewActions";

const SCOPES = [
  { id: "merchant", label: "every time", hint: "learn this merchant" },
  { id: "this_time", label: "just this once", hint: "an exception, learns nothing" },
  { id: "merchant_amount_range", label: "by amount", hint: "only amounts like this one" },
  { id: "merchant_account", label: "this account", hint: "only on this account" },
] as const;

const FLAG_TEXT: Record<string, string> = {
  unusual_amount: "unusual amount",
  new_merchant: "new merchant",
  possible_duplicate: "possible duplicate",
  possible_reimbursement: "may be a reimbursement",
  ambiguous_merchant: "this merchant varies",
};

/** Picks a category, then how widely to learn from it. */
export function Picker({ open, onClose, groups, current, waiting, onPick }: { open: boolean; onClose: () => void; groups: CategoryGroup[]; current?: string; waiting: number; onPick: (category: string, scope: string) => void }) {
  const [category, setCategory] = useState<string>("");
  const [scope, setScope] = useState<string>("merchant");
  useEffect(() => {
    if (open) {
      setCategory("");
      setScope("merchant");
    }
  }, [open]);
  const spending = groups.filter((g) => g.bucket !== "neutral" || g.id === "nt_transfers");
  return (
    <Sheet title={category ? "how widely should it learn?" : "which category?"} open={open} onClose={onClose}>
      {!category ? (
        <div className="stack">
          {spending.map((g) => (
            <div key={g.id} className="stack">
              <p className="muted">{g.name}</p>
              <div className="chips">
                {g.categories.map((c) => (
                  <Chip key={c.id} on={c.id === current} onClick={() => setCategory(c.id)}>
                    {c.name}
                  </Chip>
                ))}
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="stack">
          <p>{CATEGORY_LABEL(category, groups)}</p>
          <div className="chips" role="radiogroup" aria-label="scope">
            {SCOPES.map((s) => (
              <Chip key={s.id} on={scope === s.id} onClick={() => setScope(s.id)} label={`${s.label}: ${s.hint}`}>
                {s.label}
              </Chip>
            ))}
          </div>
          <p className="muted">
            {SCOPES.find((s) => s.id === scope)?.hint}
            {scope !== "this_time" && waiting > 0 ? `. ${waiting} more waiting from this merchant will follow.` : ""}
          </p>
          <div className="row">
            <button className="text-button" onClick={() => setCategory("")}>
              back
            </button>
            <button className="button button-primary" onClick={() => onPick(category, scope)}>
              save
            </button>
          </div>
        </div>
      )}
    </Sheet>
  );
}

function Card({ item, groups, waiting, onConfirm, onChange }: { item: QueueItem; groups: CategoryGroup[]; waiting: number; onConfirm: () => void; onChange: () => void }) {
  const t = item.transaction;
  const sg = item.suggestion;
  const swipe = useSwipeCard(t.id, () => (onConfirm(), true), onChange, !!sg);
  return (
    <div
      className="swipe-card"
      data-testid="review-card"
      {...swipe.handlers}
      style={{ ...swipe.style, transform: "translateX(var(--swipe-x)) rotate(var(--swipe-rotation))", transition: swipe.phase === "drag" ? "none" : "transform 0.2s" }}
    >
      <div className="row">
        <span className="swipe-merchant">{item.group_key || t.description}</span>
        <span className="swipe-amount">
          <Money cents={t.amount} exact />
        </span>
      </div>
      <p className="muted">
        {t.date}
        {t.pending ? " · pending" : ""}
      </p>
      {sg ? (
        <div className="stack">
          <p>
            <b>{CATEGORY_LABEL(sg.category, groups)}</b>
          </p>
          <p className="reason">{sg.reason || `suggested by ${sg.source}`}</p>
          {sg.alternatives.length > 0 && (
            <div className="chips" aria-label="other guesses">
              {sg.alternatives.slice(0, 3).map((a) => (
                <span key={a.category} className="muted">
                  {CATEGORY_LABEL(a.category, groups)}
                </span>
              ))}
            </div>
          )}
        </div>
      ) : (
        <p className="reason">{item.audit ? "the suggestion is hidden on purpose, so you decide on your own." : "no guess yet. pick a category and sofar will remember."}</p>
      )}
      {sg && sg.flags.length > 0 && (
        <div className="chips">
          {sg.flags.map((f) => (
            <span className="flag" key={f}>
              {FLAG_TEXT[f] ?? f}
            </span>
          ))}
        </div>
      )}
      {waiting > 0 && <p className="muted">{waiting} more from this merchant are waiting</p>}
    </div>
  );
}

export default function Review() {
  const queue = useResource<{ items: QueueItem[]; total: number }>("/review/queue?limit=50");
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const toast = useToast();
  const { decided, decide, undo, error } = useDecisions();
  const [picker, setPicker] = useState(false);
  const shown = useRef(Date.now());
  const [outliers, setOutliers] = useState<string[]>([]);
  const groups = cats.data?.groups ?? [];

  const items = useMemo(() => (queue.data?.items ?? []).filter((i) => !decided.has(i.transaction.id)), [queue.data, decided]);
  const current = items[0];
  useEffect(() => {
    shown.current = Date.now();
  }, [current?.transaction.id]);

  const sameMerchant = current ? items.filter((i) => i.group_key === current.group_key && i.transaction.id !== current.transaction.id) : [];
  const dwell = () => Math.min(600000, Date.now() - shown.current);

  const confirm = () => {
    if (!current?.suggestion) return setPicker(true);
    const t = current.transaction;
    const label = CATEGORY_LABEL(current.suggestion.category, groups);
    decide({ txn: t.id, label, path: `/review/${t.id}/confirm`, body: { session_id: "app", dwell_ms: dwell() } });
    toast(`confirmed as ${label}`, () => undo(t.id));
  };
  const pick = (category: string, scope: string) => {
    if (!current) return;
    const t = current.transaction;
    setPicker(false);
    decide({ txn: t.id, label: CATEGORY_LABEL(category, groups), path: `/review/${t.id}/recategorize`, body: { category, scope, session_id: "app", dwell_ms: dwell() } });
    toast(`moved to ${CATEGORY_LABEL(category, groups)}`, () => undo(t.id));
  };
  const batch = async () => {
    if (!current?.suggestion) return;
    const key = current.group_key;
    const category = current.suggestion.category;
    const r = await post<{ confirmed: string[]; outliers: string[] }>("/review/batch", { merchant_key: key, category, scope: "merchant", session_id: "app" }).catch(() => null);
    if (!r) return toast("could not confirm them together. try again.");
    setOutliers(r.outliers);
    toast(`confirmed ${r.confirmed.length} from ${key}${r.outliers.length ? `. ${r.outliers.length} look unusual, so they stay for you.` : ""}`);
    bump();
  };

  // keyboard shortcuts on desktop: right confirms, left changes, b batches
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if ((e.target as HTMLElement).closest("input,textarea,select,[contenteditable],[role=dialog]")) return;
      if (e.key === "ArrowRight") confirm();
      else if (e.key === "ArrowLeft") setPicker(true);
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  });

  return (
    <section className="page" aria-label="review">
      <header className="page-head">
        <h1>review</h1>
        <span className="muted">{items.length ? `${items.length} to go` : ""}</span>
      </header>
      {error && (
        <p className="state state-error" role="alert">
          {error}
        </p>
      )}
      <Async res={queue}>
        {() =>
          current ? (
            <div className="deck">
              <Card item={current} groups={groups} waiting={sameMerchant.length} onConfirm={confirm} onChange={() => setPicker(true)} />
              <div className="swipe-actions">
                <button className="button" onClick={() => setPicker(true)}>
                  <Pencil size={16} aria-hidden="true" /> change
                </button>
                <button className="button button-primary" onClick={confirm} disabled={!current.suggestion}>
                  <Check size={16} aria-hidden="true" /> confirm
                </button>
              </div>
              {sameMerchant.length > 0 && current.suggestion && (
                <button className="text-button" onClick={batch}>
                  confirm all {sameMerchant.length + 1} from {current.group_key}
                </button>
              )}
              {outliers.length > 0 && <p className="muted">{outliers.length} from that merchant were left for you because the amount looks unusual.</p>}
            </div>
          ) : (
            <Celebrate>
              <Empty title="all caught up">{PLAY.caughtUp}</Empty>
            </Celebrate>
          )
        }
      </Async>
      <Picker open={picker} onClose={() => setPicker(false)} groups={groups} current={current?.suggestion?.category} waiting={sameMerchant.length} onPick={pick} />
    </section>
  );
}

export { newKey };
