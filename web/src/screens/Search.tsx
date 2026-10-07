import { useCallback, useEffect, useState } from "react";
import { ApiError, del, get, post, type CategoryGroup, type Txn } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { CATEGORY_LABEL, Card, Chip, Empty, Money, Page, Sheet, useToast } from "../app/ui";

type Found = { items: Txn[]; next?: string; count: number; spent: number; received: number; warnings: string[] };
type Saved = { id: string; name: string; query: string; kind: "search" | "list" | "view"; on_dashboard: boolean; count?: number };
type Action = "category" | "add_tags" | "remove_tags" | "reviewed" | "hide";

const HINT = "try: kroger amount:>50 date:lastmonth is:unreviewed tag:trip -category:dining";

export default function Search({ initial = "" }: { initial?: string }) {
  const toast = useToast();
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const saved = useResource<{ items: Saved[] }>("/saved-searches?counts=true");
  const groups = cats.data?.groups ?? [];
  const [text, setText] = useState(initial);
  const [ran, setRan] = useState("");
  const [res, setRes] = useState<Found | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [saving, setSaving] = useState(false);
  const [saveName, setSaveName] = useState("");
  const [saveKind, setSaveKind] = useState<"search" | "list" | "view">("search");
  const [action, setAction] = useState<Action>("category");
  const [category, setCategory] = useState("");
  const [tag, setTag] = useState("");
  const [preview, setPreview] = useState<{ body: Record<string, unknown>; changed: number; skipped: number } | null>(null);

  const run = useCallback(async (q: string) => {
    setBusy(true);
    setErr("");
    try {
      const r = await get<Found>("/search?limit=50&q=" + encodeURIComponent(q));
      setRes(r);
      setRan(q);
      setPicked(new Set());
    } catch (e) {
      setErr(e instanceof ApiError && e.offline ? "search needs a connection. it will work again when you are back online." : "that search did not work. try fewer filters.");
    } finally {
      setBusy(false);
    }
  }, []);

  useEffect(() => {
    if (initial) void run(initial);
  }, [initial, run]);

  const more = async () => {
    if (!res?.next) return;
    const r = await get<Found>("/search?limit=50&cursor=" + encodeURIComponent(res.next) + "&q=" + encodeURIComponent(ran));
    setRes({ ...r, items: [...res.items, ...r.items] });
  };

  const toggle = (id: string) =>
    setPicked((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const body = (extra: Record<string, unknown> = {}): Record<string, unknown> => {
    const b: Record<string, unknown> = { action, ids: [...picked], ...extra };
    if (action === "category") b.category = category;
    if (action === "add_tags" || action === "remove_tags") b.tags = tag.split(",").map((t) => t.trim()).filter(Boolean);
    return b;
  };

  const ask = async () => {
    setErr("");
    try {
      const b = body();
      const r = await post<{ changed: number; skipped: number }>("/transactions/bulk", { ...b, dry_run: true });
      setPreview({ body: b, changed: r.changed, skipped: r.skipped });
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : "that change did not work.");
    }
  };

  const apply = async () => {
    if (!preview) return;
    try {
      const r = await post<{ changed: number; event_id?: number }>("/transactions/bulk", preview.body);
      setPreview(null);
      bump();
      void run(ran);
      toast(
        r.changed === 0 ? "nothing needed changing" : `changed ${r.changed}`,
        r.event_id
          ? async () => {
              await post(`/events/${r.event_id}/undo`, {});
              bump();
              void run(ran);
            }
          : undefined,
      );
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : "that change did not work.");
    }
  };

  const save = async () => {
    try {
      await post("/saved-searches", { name: saveName, query: text, kind: saveKind, on_dashboard: saveKind === "view" });
      setSaving(false);
      setSaveName("");
      toast("saved");
      bump();
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : "could not save that.");
    }
  };

  const allChecked = res && res.items.length > 0 && res.items.every((t) => picked.has(t.id));
  const needsValue = (action === "category" && !category) || ((action === "add_tags" || action === "remove_tags") && !tag.trim());

  return (
    <Page title="search">
      <form
        className="row"
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          void run(text);
        }}
      >
        <input type="search" className="grow" aria-label="search transactions" placeholder="search" value={text} onChange={(e) => setText(e.target.value)} autoFocus />
        <button className="button button-primary" disabled={busy}>
          search
        </button>
      </form>
      <p className="muted">{HINT}</p>
      {err && (
        <p className="state state-error" role="alert">
          {err}
        </p>
      )}

      {(saved.data?.items.length ?? 0) > 0 && (
        <Card title="saved" tone="quiet">
          <div className="chips">
            {saved.data!.items.map((s) => (
              <span key={s.id} className="row">
                <Chip
                  on={ran === s.query && text === s.query}
                  onClick={() => {
                    setText(s.query);
                    void run(s.query);
                  }}
                >
                  {s.name}
                  {s.count !== undefined ? ` · ${s.count}` : ""}
                </Chip>
                <button
                  className="text-button"
                  aria-label={`remove ${s.name}`}
                  onClick={async () => {
                    await del(`/saved-searches/${s.id}`);
                    bump();
                  }}
                >
                  ×
                </button>
              </span>
            ))}
          </div>
        </Card>
      )}

      {res && (
        <>
          <p aria-live="polite">
            {res.count} {res.count === 1 ? "match" : "matches"}
            {res.spent > 0 && (
              <>
                {" "}
                · spent <Money cents={res.spent} />
              </>
            )}
            {res.received > 0 && (
              <>
                {" "}
                · received <Money cents={res.received} />
              </>
            )}
          </p>
          {res.warnings.map((w) => (
            <p className="muted" key={w}>
              {w}
            </p>
          ))}
          {ran.trim() && (
            <button className="text-button" onClick={() => setSaving(true)}>
              save this search
            </button>
          )}
          {res.items.length === 0 ? (
            <Empty title="nothing matches">loosen a filter, or check the spelling.</Empty>
          ) : (
            <>
              <label className="row">
                <input type="checkbox" checked={!!allChecked} onChange={() => setPicked(allChecked ? new Set() : new Set(res.items.map((t) => t.id)))} />
                select all shown
              </label>
              <ul className="list">
                {res.items.map((t) => (
                  <li key={t.id}>
                    <input type="checkbox" aria-label={`select ${t.payee || t.description}`} checked={picked.has(t.id)} onChange={() => toggle(t.id)} />
                    <div className="grow">
                      <b>{t.payee || t.description}</b>
                      <p className="muted">
                        {t.date} · {CATEGORY_LABEL(t.category_id, groups)}
                        {t.tags?.length ? " · " + t.tags.join(", ") : ""}
                        {t.reviewed ? "" : " · to review"}
                      </p>
                    </div>
                    <b>
                      <Money cents={t.amount} exact />
                    </b>
                  </li>
                ))}
              </ul>
              {res.next && (
                <button className="button" onClick={() => void more()}>
                  show more
                </button>
              )}
            </>
          )}
        </>
      )}

      {picked.size > 0 && (
        <div className="bulkbar" role="region" aria-label="change the selected transactions">
          <b>{picked.size} selected</b>
          <select aria-label="what to do" value={action} onChange={(e) => setAction(e.target.value as Action)}>
            <option value="category">set the category</option>
            <option value="add_tags">add a tag</option>
            <option value="remove_tags">remove a tag</option>
            <option value="reviewed">mark reviewed</option>
            <option value="hide">hide</option>
          </select>
          {action === "category" && (
            <select aria-label="category" value={category} onChange={(e) => setCategory(e.target.value)}>
              <option value="">pick a category</option>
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
          )}
          {(action === "add_tags" || action === "remove_tags") && <input aria-label="tags, separated by commas" placeholder="trip, tax" value={tag} onChange={(e) => setTag(e.target.value)} />}
          <button className="button button-primary" disabled={needsValue} onClick={() => void ask()}>
            preview
          </button>
          <button className="text-button" onClick={() => setPicked(new Set())}>
            clear
          </button>
        </div>
      )}

      <Sheet title="apply this change?" open={!!preview} onClose={() => setPreview(null)}>
        {preview && (
          <div className="stack">
            <p>
              this changes {preview.changed} {preview.changed === 1 ? "transaction" : "transactions"}
              {preview.skipped > 0 ? ` (${preview.skipped} already that way or not eligible)` : ""}. you can undo it right after.
            </p>
            <button className="button button-primary" onClick={() => void apply()}>
              apply
            </button>
            <button className="text-button" onClick={() => setPreview(null)}>
              not now
            </button>
          </div>
        )}
      </Sheet>

      <Sheet title="save this search" open={saving} onClose={() => setSaving(false)}>
        <form
          className="stack"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <label className="field">
            name
            <input value={saveName} onChange={(e) => setSaveName(e.target.value)} maxLength={60} autoFocus />
          </label>
          <label className="field">
            kind
            <select value={saveKind} onChange={(e) => setSaveKind(e.target.value as typeof saveKind)}>
              <option value="search">a saved search</option>
              <option value="list">a smart list (shows how many it holds)</option>
              <option value="view">a view on home</option>
            </select>
          </label>
          <button className="button button-primary" disabled={!saveName.trim()}>
            save
          </button>
        </form>
      </Sheet>
    </Page>
  );
}
