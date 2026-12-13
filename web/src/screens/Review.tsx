import { PLAY } from "../play/copy";
import { Celebrate } from "../play/Celebrate";
import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowLeft, ArrowRight, Check, CheckCheck } from "lucide-react";
import { navigate } from "../app/router";
import { Merchant, dateLabel } from "./TxRow";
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
        <>
          {spending.map((g) => (
            <div key={g.id}>
              <span className="design-sheet-label">{g.name}</span>
              <div className="design-sheet-chips">
                {g.categories.map((c) => (
                  <Chip key={c.id} on={c.id === current} onClick={() => setCategory(c.id)}>
                    {c.name}
                  </Chip>
                ))}
              </div>
            </div>
          ))}
        </>
      ) : (
        <>
          <span className="design-sheet-label">{CATEGORY_LABEL(category, groups)}</span>
          <div className="design-sheet-chips" role="radiogroup" aria-label="scope">
            {SCOPES.map((s) => (
              <Chip key={s.id} on={scope === s.id} onClick={() => setScope(s.id)} label={`${s.label}: ${s.hint}`}>
                {s.label}
              </Chip>
            ))}
          </div>
          <p className="design-sheet-help">
            {SCOPES.find((s) => s.id === scope)?.hint}
            {scope !== "this_time" && waiting > 0 ? `. ${waiting} more waiting from this merchant will follow.` : ""}
          </p>
          <button className="design-sheet-save" data-h="success" onClick={() => onPick(category, scope)}>
            save
          </button>
          <div className="design-sheet-extras">
            <button onClick={() => setCategory("")}>back</button>
          </div>
        </>
      )}
    </Sheet>
  );
}

export default function Review() {
  const queue = useResource<{ items: QueueItem[]; total: number }>("/review/queue?limit=50");
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const toast = useToast();
  const { decided, decide, undo, error } = useDecisions();
  const [picker, setPicker] = useState(false);
  const [skipped, setSkipped] = useState(0);
  const shown = useRef(Date.now());
  const [outliers, setOutliers] = useState<string[]>([]);
  const groups = cats.data?.groups ?? [];

  const open = useMemo(() => (queue.data?.items ?? []).filter((i) => !decided.has(i.transaction.id)), [queue.data, decided]);
  // "skip for now" sends the card to the back of the line; nothing is decided
  const items = useMemo(() => (open.length > 1 ? [...open.slice(skipped % open.length), ...open.slice(0, skipped % open.length)] : open), [open, skipped]);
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

  // swipe right confirms, swipe left changes; a quick flick counts, the card follows the finger and leaves with momentum
  const sg = current?.suggestion;
  const swipe = useSwipeCard(
    current?.transaction.id ?? "",
    () => {
      if (!sg) {
        setPicker(true);
        return false;
      }
      confirm();
      return true;
    },
    () => setPicker(true),
    !!sg,
    picker,
  );

  // keyboard shortcuts on desktop: right confirms, left changes
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.repeat || (e.key !== "ArrowLeft" && e.key !== "ArrowRight")) return;
      if ((e.target as HTMLElement).closest("input,textarea,select,[contenteditable],[role=dialog]")) return;
      if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
      e.preventDefault();
      if (e.key === "ArrowRight") swipe.confirm(true);
      else setPicker(true);
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  });

  const t = current?.transaction;
  const total = Math.max(queue.data?.total ?? items.length, items.length);
  const position = Math.max(1, total - items.length + 1);
  return (
    <section className="page" aria-label="review">
      <div className="page-heading">
        <div>
          <h1>review</h1>
        </div>
      </div>
      {error && (
        <p className="state state-error" role="alert">
          {error}
        </p>
      )}
      <Async res={queue}>
        {() => (
          <div className="review-layout">
            <section className="review-main">
              {current && t ? (
                <>
                  <div className="review-progress">
                    <span>{items.length} left</span>
                    <span>
                      transaction {position} of {total}
                    </span>
                  </div>
                  <div className="review-progress-track">
                    <span style={{ width: `${(position / Math.max(1, total)) * 100}%` }} />
                  </div>
                  <div className="review-card-stage" style={swipe.style}>
                    <div className="review-drag-tint review-drag-confirm" style={{ opacity: Math.min(0.45, Math.max(0, swipe.x / 70) * 0.45) }} />
                    <div className="review-drag-tint review-drag-change" style={{ opacity: Math.min(0.5, Math.max(0, -swipe.x / 70) * 0.5) }} />
                    <span className="review-drag-cue review-drag-cue-confirm" aria-hidden="true" style={{ opacity: Math.max(0, Math.min(1, swipe.x / 70)), transform: `scale(${swipe.x > 90 ? 1.12 : 0.8})` }}>
                      confirm ✓
                    </span>
                    <span className="review-drag-cue review-drag-cue-change" aria-hidden="true" style={{ opacity: Math.max(0, Math.min(1, -swipe.x / 70)), transform: `scale(${swipe.x < -90 ? 1.12 : 0.8})` }}>
                      change ←
                    </span>
                    <div className="review-card card" data-testid="review-card" data-phase={swipe.phase} {...swipe.handlers}>
                      <div className="review-kind">{t.pending ? "pending transaction" : "new transaction"}</div>
                      <Merchant name={(t.payee || current.group_key || t.description).toLowerCase()} />
                      <h2>{(t.payee || current.group_key || t.description).toLowerCase()}</h2>
                      {/* the name above is the bank feed's guess; this is what the bank actually wrote */}
                      {t.description && <p className="footnote bank-text">{t.description}</p>}
                      <div className="review-amount">
                        <Money cents={t.amount} exact />
                      </div>
                      <div className="review-card-meta">
                        <span>{dateLabel(t.date)}</span>
                        {t.pending && <span>· pending</span>}
                      </div>
                      <p>{sg ? "looks like this belongs in…" : "no guess yet. pick a category and sofar will remember."}</p>
                      {sg ? (
                        <div className="review-suggestion">
                          <span>we think it’s</span>
                          <strong>{CATEGORY_LABEL(sg.category, groups)}</strong>
                          <small>{(sg.reason || `suggested by ${sg.source}`).replace(/(?<=[a-z])_(?=[a-z])/g, " ")}</small>
                        </div>
                      ) : (
                        <div className="review-suggestion">
                          <span>no suggestion</span>
                          <strong>pick one</strong>
                          <small>{current.audit ? "the suggestion is hidden on purpose, so you decide on your own." : "you can change this"}</small>
                        </div>
                      )}
                      {sg && sg.alternatives.length > 0 && (
                        <p className="review-alternatives" aria-label="other guesses">
                          {sg.alternatives.slice(0, 3).map((a) => CATEGORY_LABEL(a.category, groups)).join(" · ")}
                        </p>
                      )}
                      {sg && sg.flags.length > 0 && (
                        <div className="review-chips">
                          {sg.flags.map((f) => (
                            <span className="flag" key={f}>
                              {FLAG_TEXT[f] ?? f}
                            </span>
                          ))}
                        </div>
                      )}
                      {sameMerchant.length > 0 && <p className="review-note">{sameMerchant.length} more from this merchant are waiting</p>}
                      {sameMerchant.length > 0 && sg && (
                        <button className="text-button review-batch" onClick={batch} data-h="tap">
                          confirm all {sameMerchant.length + 1} from {(t.payee || current.group_key || t.description).toLowerCase()}
                        </button>
                      )}
                      {items.length > 1 && (
                        <button className="review-skip" onClick={() => setSkipped((n) => n + 1)} type="button">
                          skip for now
                          <ArrowRight size={16} aria-hidden="true" />
                        </button>
                      )}
                      <div className="swipe-hint">swipe left to change · swipe right to confirm</div>
                    </div>
                  </div>
                  <div className="review-actions">
                    <button className="button" data-h="sheet" onClick={() => setPicker(true)}>
                      <ArrowLeft size={17} aria-hidden="true" />
                      change category
                    </button>
                    <button className="button primary" data-h="success" onClick={() => swipe.confirm(true)} disabled={!sg}>
                      <Check size={17} aria-hidden="true" />
                      confirm
                    </button>
                  </div>
                  {outliers.length > 0 && <p className="footnote">{outliers.length} from that merchant were left for you because the amount looks unusual.</p>}
                </>
              ) : (
                <Celebrate>
                  <div className="card empty">
                    <span className="empty-icon">
                      <CheckCheck size={33} aria-hidden="true" />
                    </span>
                    <h2>all caught up</h2>
                    <p>{PLAY.caughtUp}</p>
                    <button className="button" onClick={() => navigate("home")}>
                      back to your overview
                      <ArrowRight size={16} aria-hidden="true" />
                    </button>
                  </div>
                </Celebrate>
              )}
            </section>
          </div>
        )}
      </Async>
      <Picker open={picker} onClose={() => setPicker(false)} groups={groups} current={current?.suggestion?.category} waiting={sameMerchant.length} onPick={pick} />
    </section>
  );
}

export { newKey };
