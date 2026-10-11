import { useState } from "react";
import { ApiError, post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, CATEGORY_LABEL, Card, Money, Page, Status, useToast } from "../app/ui";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");

type Line = { id: number; order_id: string; date: string; title: string; amount: number };
type Match = { txn_id: string; date: string; amount: number; description: string; lines: Line[]; orders: string[]; ambiguous: boolean; choices?: number[][] };
type Item = { description: string; amount: number; category?: string };
type Proposal = { txn_id: string; items: Item[]; missing?: number; extra?: number };
type Groups = { groups: { categories: { id: string; name: string }[] }[] };

function Itemize({ m, onDone }: { m: Match; onDone: () => void }) {
  const cats = useResource<Groups>("/categories");
  const prop = useResource<Proposal>(`/orders/charges/${m.txn_id}/proposal`);
  const toast = useToast();
  const [chosen, setChosen] = useState<Item[] | null>(null);
  const [err, setErr] = useState("");
  const flat = cats.data?.groups.flatMap((g) => g.categories) ?? [];
  return (
    <Async res={prop} empty={(p) => p.items.length === 0 && "pick which order lines this charge paid for first"}>
      {(p) => {
        const mine = chosen ?? p.items;
        return (
          <div className="stack">
            <ul className="list stack-list">
              {mine.map((it, i) => (
                <li key={i}>
                  <div className="row">
                    <span className="grow">{it.description}</span>
                    <Money cents={it.amount} exact />
                  </div>
                  <select aria-label={`category for ${it.description}`} value={it.category ?? ""} onChange={(e) => setChosen(mine.map((x, j) => (j === i ? { ...x, category: e.target.value } : x)))}>
                    <option value="">choose</option>
                    {flat.map((c) => (
                      <option key={c.id} value={c.id}>
                        {CATEGORY_LABEL(c.id, cats.data?.groups)}
                      </option>
                    ))}
                  </select>
                </li>
              ))}
            </ul>
            {!!p.extra && (
              <p className="muted">
                the rest, <Money cents={p.extra} exact />, is tax, shipping or fees. it is shared across the lines.
              </p>
            )}
            {err && (
              <p className="state state-error" role="alert">
                {err}
              </p>
            )}
            <button
              className="button button-primary"
              disabled={mine.some((x) => !x.category)}
              onClick={async () => {
                try {
                  await post(`/orders/charges/${m.txn_id}/apply`, { items: mine });
                  toast("split it");
                  bump();
                  onDone();
                } catch (x) {
                  setErr(errText(x));
                }
              }}
            >
              split the charge
            </button>
          </div>
        );
      }}
    </Async>
  );
}

function Charge({ m, onChanged }: { m: Match; onChanged: () => void }) {
  const [open, setOpen] = useState(false);
  const [pick, setPick] = useState<number[] | null>(null);
  const [err, setErr] = useState("");
  const chosen = !m.ambiguous || pick !== null;
  const choose = async (ids: number[]) => {
    try {
      await post(`/orders/charges/${m.txn_id}/choose`, { line_ids: ids });
      setPick(ids);
    } catch (x) {
      setErr(errText(x));
    }
  };
  return (
    <section className="card card-quiet" aria-label={m.description}>
      <div className="row">
        <div className="grow">
          <b>{m.description}</b>
          <div className="muted">
            {m.date} · {m.orders.length} {m.orders.length === 1 ? "order" : "orders"}
          </div>
        </div>
        <Money cents={m.amount} exact />
      </div>
      {m.ambiguous && !pick && (
        <div className="stack">
          <Status kind="warn">more than one set of items adds up to this</Status>
          {(m.choices ?? []).map((ids, i) => (
            <div className="row" key={i}>
              <span className="grow">option {i + 1}: {ids.length} items</span>
              <button className="button" onClick={() => choose(ids)}>
                this one
              </button>
            </div>
          ))}
        </div>
      )}
      {!m.ambiguous && (
        <ul className="list">
          {m.lines.map((l) => (
            <li key={l.id}>
              <span className="grow">{l.title}</span>
              <Money cents={l.amount} exact />
            </li>
          ))}
        </ul>
      )}
      {err && (
        <p className="state state-error" role="alert">
          {err}
        </p>
      )}
      {chosen && (
        <>
          <button
            className="button"
            aria-expanded={open}
            onClick={async () => {
              if (!open && !m.ambiguous) await choose(m.lines.map((l) => l.id));
              setOpen(!open);
            }}
          >
            {open ? "hide" : "split by item"}
          </button>
          {open && <Itemize m={m} onDone={onChanged} />}
        </>
      )}
    </section>
  );
}

export default function Orders() {
  const [text, setText] = useState("");
  const [words, setWords] = useState("amazon, amzn");
  const [sent, setSent] = useState<{ lines: number; new: number } | null>(null);
  const [err, setErr] = useState("");
  const [found, setFound] = useState<Match[] | null>(null);
  return (
    <Page title="order history">
      <Card title="1. bring in your orders">
        <p className="muted">export your order history from the shop (for amazon, the "request my data" order csv) and choose the file. it stays on this server.</p>
        <label className="field">
          the order history file
          <input
            type="file"
            accept=".csv,text/csv"
            onChange={async (e) => {
              const f = e.target.files?.[0];
              if (!f) return;
              setErr("");
              try {
                setSent(await post("/orders/import", { content: await f.text() }));
              } catch (x) {
                setErr(errText(x));
              }
              e.target.value = "";
            }}
          />
        </label>
        {sent && (
          <p>
            read {sent.lines} lines, {sent.new} of them new.
          </p>
        )}
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
      </Card>
      <Card title="2. find the charges they belong to">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              const out = await post<{ matches: Match[] }>("/orders/match", { words: words.split(",").map((w) => w.trim()).filter(Boolean) });
              setFound(out.matches);
            } catch (x) {
              setErr(errText(x));
            }
          }}
        >
          <label className="field">
            how the charge reads on your statement (words, separated by commas)
            <input value={words} onChange={(e) => setWords(e.target.value)} />
          </label>
          <button className="button">find them</button>
        </form>
      </Card>
      {found && found.length === 0 && <p className="muted">no charge adds up to any of your orders yet.</p>}
      {found && found.length > 0 && (
        <div className="stack">
          {found.map((m) => (
            <Charge key={m.txn_id} m={m} onChanged={() => setFound(found.filter((x) => x.txn_id !== m.txn_id))} />
          ))}
        </div>
      )}
    </Page>
  );
}
