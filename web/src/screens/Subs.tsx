import { useState } from "react";
import { ApiError, post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, Status, useToast } from "../app/ui";
import { toCents } from "./Money";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");

type SubRow = { item_id: string; name: string; kind: string; amount: number; annual: number; monthly: number; next: string; increases: { date: string; amount: number }[]; group: string };
type Overview = { rows: SubRow[]; monthly_total: number; annual_total: number; renewals: { date: string; name: string; amount: number }[]; duplicates: { group: string; names: string[]; why: string }[] };
type Trial = { id: string; name: string; started_on: string; converts_on: string; amount: number; state: string; detected: boolean };
type Cancellation = { id: string; name: string; cancelled_on: string; state: string; last_charge_on: string | null; note: string };
type Toolkit = { talking_points: string[]; letter: string };

function Overviewcard() {
  const res = useResource<Overview>("/subscriptions/overview");
  return (
    <Async res={res} empty={(d) => d.rows.length === 0 && "no subscriptions or bills found yet"}>
      {(d) => (
        <>
          <Card>
            <p className="muted">what your subscriptions and bills cost</p>
            <p className="big">
              <Money cents={d.annual_total} /> <span className="muted">a year</span>
            </p>
            <p className="muted">
              about <Money cents={d.monthly_total} /> a month
            </p>
          </Card>
          {d.duplicates.length > 0 && (
            <Card title="possible overlap" tone="quiet">
              <ul className="list stack-list">
                {d.duplicates.map((x) => (
                  <li key={x.group}>
                    <b>{x.names.join(" and ")}</b>
                    <span className="muted">{x.why}</span>
                  </li>
                ))}
              </ul>
            </Card>
          )}
          <Card title="coming up">
            <ul className="list">
              {d.renewals.slice(0, 8).map((x, i) => (
                <li key={i}>
                  <span className="grow">
                    {x.date} · {x.name}
                  </span>
                  <Money cents={x.amount} />
                </li>
              ))}
            </ul>
          </Card>
          <Card title="all of them">
            <ul className="list stack-list">
              {d.rows.map((r) => (
                <li key={r.item_id}>
                  <div className="row">
                    <span className="grow">
                      {r.name} <span className="muted">{r.kind}</span>
                    </span>
                    <span>
                      <Money cents={r.annual} /> a year
                    </span>
                  </div>
                  {r.increases?.length > 0 && <Status kind="warn">price went up on {r.increases[r.increases.length - 1].date}</Status>}
                </li>
              ))}
            </ul>
          </Card>
        </>
      )}
    </Async>
  );
}

function Trials() {
  const res = useResource<{ items: Trial[] }>("/trials");
  const found = useResource<{ candidates: { name: string; started_on: string; converts_on: string; amount: number }[] }>("/trials/detect");
  const toast = useToast();
  return (
    <Card title="free trials">
      <Async res={res} empty={(d) => d.items.length === 0 && "no trials being watched"}>
        {(d) => (
          <ul className="list stack-list">
            {d.items.map((t) => (
              <li key={t.id}>
                <div className="row">
                  <span className="grow">
                    {t.name} <span className="muted">turns into <Money cents={t.amount} /> on {t.converts_on}</span>
                  </span>
                  <Status kind={t.state === "active" ? "warn" : "ok"}>{t.state}</Status>
                </div>
                {t.state === "active" && (
                  <div className="row">
                    <button
                      className="button"
                      onClick={async () => {
                        await post(`/trials/${t.id}/state`, { state: "cancelled" });
                        bump();
                      }}
                    >
                      i cancelled it
                    </button>
                    <button
                      className="button"
                      onClick={async () => {
                        await post(`/trials/${t.id}/state`, { state: "converted" });
                        bump();
                      }}
                    >
                      keeping it
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
      </Async>
      {found.data && found.data.candidates.length > 0 && (
        <div className="stack">
          <p className="muted">these first charges look like a trial. nothing is watched until you say so.</p>
          {found.data.candidates.map((c) => (
            <div className="row" key={c.name + c.started_on}>
              <span className="grow">
                {c.name} · started {c.started_on}
              </span>
              <button
                className="button"
                onClick={async () => {
                  await post("/trials", { name: c.name, started_on: c.started_on, converts_on: c.converts_on, amount: c.amount, detected: true });
                  toast("watching it");
                  bump();
                }}
              >
                watch it
              </button>
            </div>
          ))}
        </div>
      )}
    </Card>
  );
}

function Cancellations() {
  const res = useResource<{ items: Cancellation[] }>("/cancellations");
  const [name, setName] = useState("");
  const [err, setErr] = useState("");
  return (
    <Card title="things you cancelled">
      <p className="muted">sofar watches for a charge after the date you cancelled, and tells you if one lands.</p>
      <Async res={res} empty={(d) => d.items.length === 0 && "nothing yet"}>
        {(d) => (
          <ul className="list stack-list">
            {d.items.map((c) => (
              <li key={c.id}>
                <div className="row">
                  <span className="grow">
                    {c.name} <span className="muted">cancelled {c.cancelled_on}</span>
                  </span>
                  <Status kind={c.state === "charged" ? "bad" : c.state === "verified" ? "ok" : "warn"}>{c.state}</Status>
                </div>
                {c.state === "charged" && <span className="muted">charged again on {c.last_charge_on}. it may be worth asking them about it.</span>}
              </li>
            ))}
          </ul>
        )}
      </Async>
      <form
        className="row"
        onSubmit={async (e) => {
          e.preventDefault();
          setErr("");
          try {
            await post("/cancellations", { name, cancelled_on: new Date().toISOString().slice(0, 10) });
            setName("");
            bump();
          } catch (x) {
            setErr(errText(x));
          }
        }}
      >
        <label className="field grow">
          i cancelled today
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="name of the service" />
        </label>
        <button className="button" disabled={!name.trim()}>
          add
        </button>
      </form>
      {err && (
        <p className="state state-error" role="alert">
          {err}
        </p>
      )}
    </Card>
  );
}

function Negotiate() {
  const [f, setF] = useState({ name: "", old: "", current: "", ask: "" });
  const [out, setOut] = useState<Toolkit | null>(null);
  const [err, setErr] = useState("");
  const set = (k: keyof typeof f, v: string) => setF({ ...f, [k]: v });
  return (
    <Card title="a bill went up?">
      <form
        className="stack"
        onSubmit={async (e) => {
          e.preventDefault();
          setErr("");
          try {
            setOut(await post<Toolkit>("/negotiations/toolkit", { name: f.name, old_amount: toCents(f.old), current_amount: toCents(f.current), ask_amount: toCents(f.ask) }));
          } catch (x) {
            setErr(errText(x));
          }
        }}
      >
        <label className="field">
          which bill
          <input value={f.name} onChange={(e) => set("name", e.target.value)} />
        </label>
        <div className="row">
          <label className="field grow">
            it was
            <input inputMode="decimal" value={f.old} onChange={(e) => set("old", e.target.value)} />
          </label>
          <label className="field grow">
            it is now
            <input inputMode="decimal" value={f.current} onChange={(e) => set("current", e.target.value)} />
          </label>
          <label className="field grow">
            you would like
            <input inputMode="decimal" value={f.ask} onChange={(e) => set("ask", e.target.value)} />
          </label>
        </div>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
        <button className="button" disabled={!f.name.trim() || !f.current}>
          write me something to say
        </button>
      </form>
      {out && (
        <div className="stack">
          <ul>
            {out.talking_points.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
          <pre className="letter">{out.letter}</pre>
          <p className="muted">written here from your own numbers. nothing was sent anywhere.</p>
        </div>
      )}
    </Card>
  );
}

export default function Subs() {
  return (
    <Page title="subscriptions">
      <Overviewcard />
      <Trials />
      <Cancellations />
      <Negotiate />
    </Page>
  );
}
