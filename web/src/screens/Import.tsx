import { useState } from "react";
import { ApiError, post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, CATEGORY_LABEL, Card, Money, Page, useToast } from "../app/ui";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");

type Account = { id: string; name: string };
type Planned = { date: string; amount: number; description: string; outcome: string; reason?: string };
type Batch = {
  id: number;
  status: string;
  summary: { total: number; add: number; duplicates: number; revive: number; hidden: number; skipped: number; from?: string; to?: string };
  rows: Planned[];
  skipped: { line: number; reason: string }[];
  categories?: { label: string; count: number; suggested: string }[];
};
type Mapping = { has_header: boolean; delimiter?: string; date: string; description: string; amount?: string; debit?: string; credit?: string; payee?: string; memo?: string; id?: string; category?: string; invert?: boolean };
type Groups = { groups: { categories: { id: string; name: string }[] }[] };

/** The first line of a CSV split into column names. A guess only: the owner confirms the mapping before anything is read. */
export function headerOf(text: string): { header: string[]; delimiter: string } {
  const first = text.split(/\r?\n/, 1)[0] ?? "";
  const delimiter = [",", ";", "\t", "|"].map((d) => [d, first.split(d).length] as const).sort((a, b) => b[1] - a[1])[0][0];
  return { header: first.split(delimiter).map((h) => h.replace(/^"|"$/g, "").trim()), delimiter };
}

export function guess(header: string[]): Mapping {
  const find = (...words: string[]) => header.find((h) => words.some((w) => h.toLowerCase().includes(w))) ?? "";
  const m: Mapping = { has_header: true, date: find("posted", "post date", "date"), description: find("description", "memo", "name", "payee", "details") };
  m.amount = find("amount");
  if (!m.amount) {
    m.debit = find("debit", "withdrawal");
    m.credit = find("credit", "deposit");
  }
  m.id = find("transaction id", "reference", "fitid");
  m.category = find("category");
  m.payee = find("payee");
  m.memo = find("memo", "note");
  return m;
}

export default function Import() {
  const accts = useResource<{ items: Account[] }>("/accounts");
  const cats = useResource<Groups>("/categories");
  const toast = useToast();
  const [account, setAccount] = useState("");
  const [file, setFile] = useState<{ name: string; text: string; format: string } | null>(null);
  const [header, setHeader] = useState<string[]>([]);
  const [mapping, setMapping] = useState<Mapping | null>(null);
  const [batch, setBatch] = useState<Batch | null>(null);
  const [catMap, setCatMap] = useState<Record<string, string>>({});
  const [done, setDone] = useState<{ id: number } | null>(null);
  const [err, setErr] = useState("");
  const flat = cats.data?.groups.flatMap((g) => g.categories) ?? [];

  const pick = async (f: File | undefined) => {
    setErr("");
    setBatch(null);
    setDone(null);
    if (!f) return;
    const ext = f.name.split(".").pop()?.toLowerCase() ?? "";
    const format = ["csv", "ofx", "qfx", "qif"].includes(ext) ? ext : "csv";
    const text = await f.text();
    setFile({ name: f.name, text, format });
    if (format === "csv") {
      const { header: h, delimiter } = headerOf(text);
      setHeader(h);
      setMapping({ ...guess(h), delimiter });
    } else setMapping(null);
  };

  const preview = async () => {
    if (!file) return;
    setErr("");
    try {
      const b = await post<Batch>("/imports", { account_id: account, format: file.format, filename: file.name, content: file.text, ...(file.format === "csv" ? { mapping: clean(mapping!) } : {}) });
      setBatch(b);
      setCatMap(Object.fromEntries((b.categories ?? []).map((c) => [c.label, c.suggested])));
    } catch (x) {
      setErr(errText(x));
    }
  };

  const col = (k: keyof Mapping, label: string, optional = true) => (
    <label className="field" key={k}>
      {label}
      <select value={(mapping?.[k] as string) ?? ""} onChange={(e) => setMapping({ ...mapping!, [k]: e.target.value })}>
        {optional && <option value="">none</option>}
        {header.map((h) => (
          <option key={h} value={h}>
            {h}
          </option>
        ))}
      </select>
    </label>
  );

  return (
    <Page title="import a file">
      <Card title="1. the file">
        <Async res={accts}>
          {(a) => (
            <div className="stack">
              <label className="field">
                into which account
                <select value={account} onChange={(e) => setAccount(e.target.value)}>
                  <option value="">choose</option>
                  {a.items.map((x) => (
                    <option key={x.id} value={x.id}>
                      {x.name}
                    </option>
                  ))}
                </select>
              </label>
              <label className="field">
                a csv, ofx, qfx or qif file, from your bank or another budgeting app
                <input type="file" accept=".csv,.ofx,.qfx,.qif,text/csv" onChange={(e) => void pick(e.target.files?.[0])} />
              </label>
            </div>
          )}
        </Async>
      </Card>
      {mapping && (
        <Card title="2. which column is which">
          <div className="stack">
            {col("date", "date", false)}
            {col("description", "description", false)}
            {col("amount", "amount (one column, money out is negative)")}
            {!mapping.amount && (
              <>
                {col("debit", "money out")}
                {col("credit", "money in")}
              </>
            )}
            {col("payee", "payee")}
            {col("memo", "memo")}
            {col("id", "the bank's own id for the row")}
            {col("category", "category (you choose what each one means in the next step)")}
            <label className="check">
              <input type="checkbox" checked={!!mapping.invert} onChange={(e) => setMapping({ ...mapping, invert: e.target.checked })} /> spending shows as positive numbers (many card exports do)
            </label>
          </div>
        </Card>
      )}
      {file && (
        <Card title="3. look before anything is saved">
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <button className="button" disabled={!account || (file.format === "csv" && (!mapping?.date || !mapping?.description || (!mapping?.amount && !mapping?.debit && !mapping?.credit)))} onClick={preview}>
            show me what would happen
          </button>
        </Card>
      )}
      {batch && !done && (
        <Card title="what would happen">
          <p>
            {batch.summary.add} new, {batch.summary.duplicates} already here{batch.summary.revive ? `, ${batch.summary.revive} brought back` : ""}
            {batch.summary.skipped ? `, ${batch.summary.skipped} could not be read` : ""}.
            {batch.summary.from ? ` ${batch.summary.from} to ${batch.summary.to}.` : ""}
          </p>
          <ul className="list">
            {batch.rows.slice(0, 8).map((r, i) => (
              <li key={i}>
                <span className="grow">
                  {r.date} · {r.description}
                </span>
                <Money cents={r.amount} exact />
                <span className="muted">{r.outcome}</span>
              </li>
            ))}
          </ul>
          {batch.skipped.length > 0 && <p className="muted">for example line {batch.skipped[0].line}: {batch.skipped[0].reason}</p>}
          {(batch.categories?.length ?? 0) > 0 && (
            <div className="stack">
              <h3>their categories, your categories</h3>
              <p className="muted">pick what each one means here. rows still wait for your review, with your pick pre-selected as a suggestion. leave it as "decide later" to let sofar suggest.</p>
              {batch.categories!.map((c) => (
                <label className="field" key={c.label}>
                  {c.label} <span className="muted">({c.count})</span>
                  <select value={catMap[c.label] ?? ""} onChange={(e) => setCatMap({ ...catMap, [c.label]: e.target.value })}>
                    <option value="">decide later</option>
                    {flat.map((x) => (
                      <option key={x.id} value={x.id}>
                        {CATEGORY_LABEL(x.id, cats.data?.groups)}
                      </option>
                    ))}
                  </select>
                </label>
              ))}
            </div>
          )}
          <button
            className="button button-primary"
            disabled={batch.summary.add + batch.summary.revive === 0}
            onClick={async () => {
              setErr("");
              try {
                await post(`/imports/${batch.id}/apply`, { category_map: catMap });
                setDone({ id: batch.id });
                toast("imported");
                bump();
              } catch (x) {
                setErr(errText(x));
              }
            }}
          >
            import {batch.summary.add + batch.summary.revive}
          </button>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
        </Card>
      )}
      {done && (
        <Card title="imported">
          <p>they are in your review queue. you can take the whole import back.</p>
          <button
            className="button"
            onClick={async () => {
              await post(`/imports/${done.id}/undo`, {});
              toast("import undone");
              setDone(null);
              setBatch(null);
              bump();
            }}
          >
            undo this import
          </button>
        </Card>
      )}
    </Page>
  );
}

function clean(m: Mapping): Mapping {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(m)) if (v !== "" && v !== undefined && v !== false) out[k] = v;
  out.has_header = true;
  return out as unknown as Mapping;
}
