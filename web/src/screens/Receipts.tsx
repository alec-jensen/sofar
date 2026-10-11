import { useState } from "react";
import { ApiError, del, post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, CATEGORY_LABEL, Card, Money, Page, Status, useToast } from "../app/ui";
import { toCents } from "./Money";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");

type Item = { description: string; amount: number; category?: string };
type Receipt = { id: string; filename: string; mime: string; uploaded_at: string; merchant: string; date: string | null; total: number | null; items: Item[]; txn_id: string | null; match_state: string; suggested_txn_id: string | null; ocr_error?: string; file_purged_at: string | null };
type Candidate = { txn_id: string; date: string; amount: number; description: string; score: number };
type Proposal = { txn_id: string; items: Item[]; missing: number; extra: number };
type Groups = { groups: { categories: { id: string; name: string }[] }[] };

const STATE: Record<string, [string, "ok" | "warn" | "bad"]> = {
  unmatched: ["not matched yet", "warn"],
  suggested: ["a match is waiting for you", "warn"],
  confirmed: ["matched", "ok"],
};

function Detail({ id, onClose }: { id: string; onClose: () => void }) {
  const res = useResource<{ receipt: Receipt; candidates: Candidate[] }>(`/receipts/${id}`);
  const cats = useResource<Groups>("/categories");
  const toast = useToast();
  const [form, setForm] = useState<{ merchant: string; date: string; total: string } | null>(null);
  const [lines, setLines] = useState<Item[] | null>(null);
  const [err, setErr] = useState("");
  const rc = res.data?.receipt;
  const matched = rc?.match_state === "confirmed" && rc.txn_id;
  const proposal = useResource<Proposal>(matched ? `/receipts/${id}/proposal` : null);
  const flat = cats.data?.groups.flatMap((g) => g.categories) ?? [];
  const mine = lines ?? proposal.data?.items ?? [];
  return (
    <Card title={rc ? rc.merchant || rc.filename : "receipt"}>
      <Async res={res}>
        {(d) => {
          const f = form ?? { merchant: d.receipt.merchant, date: d.receipt.date ?? "", total: d.receipt.total ? (d.receipt.total / 100).toFixed(2) : "" };
          return (
            <div className="stack">
              {d.receipt.ocr_error && <p className="state">{d.receipt.ocr_error}</p>}
              {d.receipt.file_purged_at ? <p className="muted">the picture was removed after matching; the details stay.</p> : <a href={`/api/v1/receipts/${id}/file`} target="_blank" rel="noreferrer">open the picture</a>}
              <form
                className="stack"
                onSubmit={async (e) => {
                  e.preventDefault();
                  setErr("");
                  try {
                    await put(`/receipts/${id}`, { merchant: f.merchant, date: f.date, total: toCents(f.total), items: d.receipt.items });
                    setForm(null);
                    toast("saved");
                    bump();
                  } catch (x) {
                    setErr(errText(x));
                  }
                }}
              >
                <label className="field">
                  where
                  <input value={f.merchant} onChange={(e) => setForm({ ...f, merchant: e.target.value })} />
                </label>
                <div className="row">
                  <label className="field grow">
                    date
                    <input type="date" value={f.date} onChange={(e) => setForm({ ...f, date: e.target.value })} />
                  </label>
                  <label className="field grow">
                    total
                    <input inputMode="decimal" value={f.total} onChange={(e) => setForm({ ...f, total: e.target.value })} />
                  </label>
                </div>
                {err && (
                  <p className="state state-error" role="alert">
                    {err}
                  </p>
                )}
                <button className="button">save details</button>
              </form>
              {d.receipt.match_state !== "confirmed" && (
                <div className="stack">
                  <h3>which charge is it?</h3>
                  {d.candidates.length === 0 && <p className="muted">nothing close yet. add the date and total above.</p>}
                  <ul className="list">
                    {d.candidates.map((c) => (
                      <li key={c.txn_id}>
                        <span className="grow">
                          {c.date} · {c.description}
                        </span>
                        <Money cents={c.amount} exact />
                        <button
                          className="button"
                          onClick={async () => {
                            await post(`/receipts/${id}/confirm`, { txn_id: c.txn_id });
                            bump();
                          }}
                        >
                          this one
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {matched && proposal.data && proposal.data.items.length > 0 && (
                <div className="stack">
                  <h3>split the charge by what was bought</h3>
                  <ul className="list stack-list">
                    {mine.map((it, i) => (
                      <li key={i}>
                        <div className="row">
                          <span className="grow">{it.description}</span>
                          <Money cents={it.amount} exact />
                        </div>
                        <select
                          aria-label={`category for ${it.description}`}
                          value={it.category ?? ""}
                          onChange={(e) => setLines(mine.map((x, j) => (j === i ? { ...x, category: e.target.value } : x)))}
                        >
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
                  {proposal.data.extra !== 0 && (
                    <p className="muted">
                      the rest, <Money cents={proposal.data.extra} exact />, is tax, tip or fees. it is shared across the lines.
                    </p>
                  )}
                  <button
                    className="button button-primary"
                    disabled={mine.some((x) => !x.category)}
                    onClick={async () => {
                      try {
                        await post(`/receipts/${id}/apply`, { items: mine });
                        toast("split it");
                        bump();
                        onClose();
                      } catch (x) {
                        setErr(errText(x));
                      }
                    }}
                  >
                    split it
                  </button>
                </div>
              )}
              <div className="row">
                {d.receipt.match_state === "confirmed" && (
                  <button
                    className="button"
                    onClick={async () => {
                      await post(`/receipts/${id}/detach`, {});
                      bump();
                    }}
                  >
                    not this charge
                  </button>
                )}
                <button
                  className="button"
                  onClick={async () => {
                    await del(`/receipts/${id}`);
                    bump();
                    onClose();
                  }}
                >
                  delete receipt
                </button>
                <button className="button" onClick={onClose}>
                  close
                </button>
              </div>
            </div>
          );
        }}
      </Async>
    </Card>
  );
}

export default function Receipts() {
  const res = useResource<{ items: Receipt[] }>("/receipts");
  const [open, setOpen] = useState("");
  const [err, setErr] = useState("");
  const toast = useToast();
  return (
    <Page title="receipts">
      <Card title="add a receipt">
        <label className="field">
          a photo or a pdf, up to 10 mb
          <input
            type="file"
            accept="image/*,application/pdf"
            onChange={async (e) => {
              const file = e.target.files?.[0];
              if (!file) return;
              setErr("");
              try {
                const content_base64 = await new Promise<string>((ok, no) => {
                  const r = new FileReader();
                  r.onload = () => ok(String(r.result).split(",")[1] ?? "");
                  r.onerror = () => no(new Error("that file could not be read."));
                  r.readAsDataURL(file);
                });
                const rc = await post<Receipt>("/receipts", { filename: file.name, content_base64 });
                toast("added");
                setOpen(rc.id);
                bump();
              } catch (x) {
                setErr(errText(x));
              }
              e.target.value = "";
            }}
          />
        </label>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
      </Card>
      {open && <Detail id={open} onClose={() => setOpen("")} />}
      <Async res={res} empty={(d) => d.items.length === 0 && "no receipts yet"}>
        {(d) => (
          <Card title="your receipts">
            <ul className="list">
              {d.items.map((r) => {
                const [label, kind] = STATE[r.match_state] ?? [r.match_state, "warn" as const];
                return (
                  <li key={r.id}>
                    <button className="text-button grow" style={{ textAlign: "start" }} onClick={() => setOpen(r.id)}>
                      {r.merchant || r.filename} <span className="muted">{r.date ?? ""}</span>
                    </button>
                    {r.total ? <Money cents={r.total} exact /> : null}
                    <Status kind={kind}>{label}</Status>
                  </li>
                );
              })}
            </ul>
          </Card>
        )}
      </Async>
    </Page>
  );
}
