import { useState } from "react";
import { useResource } from "../data/useResource";
import { get, patch, post, type Home } from "../data/client";
import { bump } from "../data/sync";
import { Async, Card, Money, Page, Status, useToast } from "../app/ui";
import { toCents } from "./Money";
import { dollars } from "../shell/format";
import { navigate } from "../app/router";
import InsightFeed from "./InsightFeed";

type Forecast = { month: string; plan_so_far: number; plan_expected: number; extras: { label: string; amount: number }[]; suggestions: { label: string; amount: number }[] };

export function Insights() {
  const home = useResource<Home>("/home");
  const fc = useResource<Forecast>(home.data ? `/months/${home.data.month}/forecast` : null);
  return (
    <Page title="insights">
      <Card title="this month's plan">
        <Async res={fc}>
          {(f) => (
            <>
              <p>
                <Money cents={f.plan_so_far} /> of an expected <Money cents={f.plan_expected} /> has arrived.
              </p>
              {f.extras.length > 0 && (
                <ul className="list">
                  {f.extras.map((e) => (
                    <li key={e.label}>
                      <span>{e.label}</span>
                      <b>
                        <Money cents={e.amount} />
                      </b>
                    </li>
                  ))}
                </ul>
              )}
              {f.suggestions.map((s) => (
                <p key={s.label} className="muted">
                  {s.label}
                </p>
              ))}
            </>
          )}
        </Async>
      </Card>
      <InsightFeed />
      <Card tone="quiet">
        <p className="muted">nothing here changes your numbers. the month's recap is under "how the month went".</p>
      </Card>
    </Page>
  );
}

type Afford = { amount: number; fits: boolean; spend_left_before: number; spend_left_after: number; overspend: number; source: string | null; per_day_after: number };
const SOURCE: Record<string, string> = { discretionary: "discretionary", savings: "savings", next_month: "next month's spending" };

export function Buy() {
  const [amount, setAmount] = useState("");
  const [res, setRes] = useState<Afford | null>(null);
  const [err, setErr] = useState("");
  const cents = toCents(amount);
  return (
    <Page title="should i buy this?">
      <Card>
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              setRes(await get<Afford>(`/home/can-afford?amount=${cents}`));
            } catch (x) {
              setRes(null);
              setErr((x as Error).message);
            }
          }}
        >
          <label className="field">
            how much is it?
            <input type="text" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} placeholder="0.00" />
          </label>
          <button className="button button-primary" disabled={cents <= 0}>
            check
          </button>
        </form>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
        {res && (
          <div aria-live="polite" className="stack">
            {res.fits ? (
              <>
                <Status kind="ok">it fits</Status>
                <p>
                  you would have {dollars(res.spend_left_after)} left, about {dollars(res.per_day_after)} a day.
                </p>
              </>
            ) : (
              <>
                <Status kind="warn">it would put you over by {dollars(res.overspend)}</Status>
                <p>if you buy it, the money would most likely come from {SOURCE[res.source ?? ""] ?? res.source}. nothing happens until you decide.</p>
              </>
            )}
            <p className="muted">this only looks ahead. it changes nothing.</p>
          </div>
        )}
      </Card>
    </Page>
  );
}

// ---- onboarding wizard (S19.7): resumable, skippable, re-runnable ----

const STEPS = ["connect", "accounts", "coverage", "recurring", "goals", "teach", "plan", "notifications"] as const;
type Step = (typeof STEPS)[number];
const STEP_KEY = "sofar.onboarding";

function savedStep(): number {
  try {
    return Math.min(STEPS.length - 1, Math.max(0, Number(localStorage.getItem(STEP_KEY) ?? 0)));
  } catch {
    return 0;
  }
}

type Account = { id: string; name: string; display_name: string; kind: string; institution: string };
type Conn = { items: { status: string; backfill_in_progress: boolean; last_ok_at: string | null }[] };

export function Onboarding() {
  const [i, setI] = useState(savedStep);
  const step: Step = STEPS[i];
  const go = (n: number) => {
    const v = Math.max(0, Math.min(STEPS.length - 1, n));
    setI(v);
    try {
      localStorage.setItem(STEP_KEY, String(v));
    } catch {
      /* resuming just starts over */
    }
  };
  const next = () => (i === STEPS.length - 1 ? navigate("home") : go(i + 1));
  const toast = useToast();
  const accts = useResource<{ items: Account[] }>(step === "accounts" ? "/accounts" : null);
  const conns = useResource<Conn>(step === "connect" || step === "coverage" ? "/connections" : null);
  const rec = useResource<{ candidates: { key: string; name: string; amount: number }[] }>(step === "recurring" ? "/recurring" : null);
  const queue = useResource<{ items: { group_key: string }[]; total: number }>(step === "teach" ? "/review/queue?limit=50" : null);
  const home = useResource<Home>(step === "plan" ? "/home" : null);
  const [token, setToken] = useState("");
  const [msg, setMsg] = useState("");
  const [goal, setGoal] = useState({ name: "", target: "", monthly: "" });

  const merchants = Object.entries((queue.data?.items ?? []).reduce<Record<string, number>>((m, x) => ((m[x.group_key] = (m[x.group_key] ?? 0) + 1), m), {})).sort((a, b) => b[1] - a[1]).slice(0, 8);

  return (
    <Page title="getting set up">
      <p className="muted" aria-live="polite">
        step {i + 1} of {STEPS.length}. you can skip any of this and come back.
      </p>
      {step === "connect" && (
        <Card title="connect your bank">
          <Async res={conns}>
            {(c) =>
              c.items.length > 0 ? (
                <Status kind="ok">connected</Status>
              ) : (
                <form
                  className="stack"
                  onSubmit={async (e) => {
                    e.preventDefault();
                    try {
                      await post("/connections/simplefin/claim", { token });
                      setToken("");
                      bump();
                    } catch (x) {
                      setMsg((x as Error).message);
                    }
                  }}
                >
                  <p className="muted">paste the setup token from simplefin bridge. sofar only ever reads.</p>
                  <input type="password" autoComplete="off" aria-label="setup token" value={token} onChange={(e) => setToken(e.target.value)} />
                  {msg && <p className="state state-error">{msg}</p>}
                  <button className="button button-primary" disabled={!token}>
                    connect
                  </button>
                </form>
              )
            }
          </Async>
        </Card>
      )}
      {step === "accounts" && (
        <Card title="what is each account?">
          <p className="muted">sofar guessed from the names. please check them: only accounts that count in the plan affect your number.</p>
          <Async res={accts} empty={(a) => a.items.length === 0 && "no accounts yet"}>
            {(a) => (
              <ul className="list">
                {a.items.map((x) => (
                  <li key={x.id}>
                    <span>{x.display_name || x.name}</span>
                    <select
                      aria-label={`what ${x.name} is`}
                      value={x.kind}
                      onChange={async (e) => {
                        await patch(`/accounts/${x.id}`, { kind: e.target.value });
                        bump();
                      }}
                    >
                      <option value="budget">counts in the plan</option>
                      <option value="tracked">tracked only</option>
                      <option value="balance_only">balance only</option>
                    </select>
                  </li>
                ))}
              </ul>
            )}
          </Async>
        </Card>
      )}
      {step === "coverage" && (
        <Card title="how far back does your data go?">
          <Async res={conns}>
            {(c) => (
              <p>
                {c.items[0]?.backfill_in_progress ? "older history is still arriving, a little each day." : "your history is in."} the first plan needs one full month of income. import a file in settings if you want more history.
              </p>
            )}
          </Async>
        </Card>
      )}
      {step === "recurring" && (
        <Card title="things that repeat">
          <Async res={rec} empty={(r) => r.candidates.length === 0 && "nothing detected yet. sofar will ask once it sees something repeat."}>
            {(r) => (
              <ul className="list">
                {r.candidates.map((c) => (
                  <li key={c.key}>
                    <span>
                      {c.name} · <Money cents={c.amount} />
                    </span>
                    <button
                      className="button"
                      onClick={async () => {
                        await post("/recurring/candidates/confirm", { key: c.key });
                        bump();
                      }}
                    >
                      yes
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Async>
        </Card>
      )}
      {step === "goals" && (
        <Card title="a goal, if you have one">
          <form
            className="stack"
            onSubmit={async (e) => {
              e.preventDefault();
              await post("/goals", { name: goal.name, target: toCents(goal.target), monthly: toCents(goal.monthly) });
              toast("goal added");
              setGoal({ name: "", target: "", monthly: "" });
              bump();
            }}
          >
            <label className="field">
              name
              <input type="text" value={goal.name} onChange={(e) => setGoal({ ...goal, name: e.target.value })} />
            </label>
            <label className="field">
              how much
              <input type="text" inputMode="decimal" value={goal.target} onChange={(e) => setGoal({ ...goal, target: e.target.value })} />
            </label>
            <label className="field">
              a month
              <input type="text" inputMode="decimal" value={goal.monthly} onChange={(e) => setGoal({ ...goal, monthly: e.target.value })} />
            </label>
            <button className="button" disabled={!goal.name || toCents(goal.target) <= 0 || toCents(goal.monthly) <= 0}>
              add goal
            </button>
          </form>
        </Card>
      )}
      {step === "teach" && (
        <Card title="teach sofar your merchants">
          <p className="muted">the places that show up most. reviewing a few now makes every day after faster.</p>
          <Async res={queue} empty={(q) => q.items.length === 0 && "nothing to teach yet"}>
            {() => (
              <>
                <ul className="list">
                  {merchants.map(([m, n]) => (
                    <li key={m}>
                      <span>{m}</span>
                      <span className="muted">{n} waiting</span>
                    </li>
                  ))}
                </ul>
                <button className="button button-primary" onClick={() => navigate("review")}>
                  start reviewing
                </button>
              </>
            )}
          </Async>
        </Card>
      )}
      {step === "plan" && (
        <Card title="your first plan">
          <Async res={home}>
            {(h) =>
              h.learning || !h.has_data ? (
                <p>your number appears once a full month of paychecks is in and reviewed. until then sofar just watches.</p>
              ) : (
                <p>
                  you can safely spend <b>{dollars(h.spend_left)}</b> this month, about {dollars(h.per_day)} a day.
                </p>
              )
            }
          </Async>
        </Card>
      )}
      {step === "notifications" && (
        <Card title="reminders">
          <p>a quiet daily nudge to review, and a note if your bank connection breaks. you choose the time in settings.</p>
          <p className="muted">on an iphone, open this page in safari, tap share, then add to home screen. notifications only work from there.</p>
          <button className="button" onClick={() => navigate("settings")}>
            choose a time
          </button>
        </Card>
      )}
      <div className="row">
        <button className="text-button" onClick={() => go(i - 1)} disabled={i === 0}>
          back
        </button>
        <button className="text-button" onClick={next}>
          {i === STEPS.length - 1 ? "finish" : "skip"}
        </button>
        {i < STEPS.length - 1 && (
          <button className="button button-primary" onClick={next}>
            next
          </button>
        )}
      </div>
    </Page>
  );
}
