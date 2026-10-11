import { useState } from "react";
import RollingNumber from "../RollingNumber";
import { age, useResource } from "../data/useResource";
import { type Home as HomeData } from "../data/client";
import { dollars } from "../shell/format";
import { Async, Money, Card, usePrivacy } from "../app/ui";
import { navigate, type Screen } from "../app/router";
import HomeExtras from "./HomeExtras";

type Explain = { sentences: string[]; spend_left_lines: { label: string; amount: number }[] };
type Owed = { receivables: { status: string; amount: number; received: number }[]; held: unknown[]; alerts: unknown[] };

function Why({ month }: { month: string }) {
  const why = useResource<Explain>(`/months/${month}/explain`);
  return (
    <Async res={why}>
      {(d) => (
        <div className="card card-quiet" aria-label="why this number">
          <ul className="list">
            {d.sentences.map((s) => (
              <li key={s}>{s}</li>
            ))}
          </ul>
          <ul className="list">
            {d.spend_left_lines.map((l) => (
              <li key={l.label}>
                <span>{l.label}</span>
                <b>
                  <Money cents={l.amount} />
                </b>
              </li>
            ))}
          </ul>
        </div>
      )}
    </Async>
  );
}

function Strip({ home, owed, showPot = true }: { home: HomeData; owed: number; showPot?: boolean }) {
  const items: { label: string; value: number; go: Screen }[] = [];
  if (showPot && home.uncategorized > 0) items.push({ label: "uncategorized", value: home.uncategorized, go: "uncategorized" });
  if (owed > 0) items.push({ label: "owed to you", value: owed, go: "owed" });
  if (home.held_deposits > 0) items.push({ label: "held until reviewed", value: home.held_deposits, go: "review" });
  if (items.length === 0) return null;
  return (
    <div className="strip" role="group" aria-label="at a glance">
      {items.map((i) => (
        <button key={i.label} className="strip-item" onClick={() => navigate(i.go)}>
          <span className="muted">{i.label}</span>
          <b>
            <Money cents={i.value} />
          </b>
        </button>
      ))}
    </div>
  );
}

/** The one prompt at a time: the most useful next thing, never a list of chores. */
function Prompt({ home, overspent }: { home: HomeData; overspent: boolean }) {
  if (overspent)
    return (
      <Card title="you are over this month" tone="warn">
        <p>choose where it should come from. nothing is decided for you.</p>
        <button className="button" onClick={() => navigate("cover")}>
          see where it could come from
        </button>
      </Card>
    );
  if (home.unreviewed_count > 0)
    return (
      <Card title="review">
        <p>{home.unreviewed_count} to look at. most take a second.</p>
        <button className="button button-primary" onClick={() => navigate("review")}>
          start
        </button>
      </Card>
    );
  if (home.uncategorized > 0)
    return (
      <Card title="uncategorized money">
        <p>
          <Money cents={home.uncategorized} /> is waiting for a job.
        </p>
        <button className="button" onClick={() => navigate("uncategorized")}>
          give it one
        </button>
      </Card>
    );
  return null;
}

export default function Home() {
  const res = useResource<HomeData>("/home");
  const owed = useResource<Owed>("/owed");
  const layout = useResource<{ cards: { kind: string; ref: string; enabled: boolean }[] }>("/dashboard");
  // the owner chooses what shows (home layout); until it loads, or if it cannot, everything shows
  const shows = (kind: string) => layout.data?.cards.find((c) => c.kind === kind)?.enabled !== false;
  const [showWhy, setShowWhy] = useState(false);
  const { hidden } = usePrivacy();
  return (
    <section className="page" aria-label="home">
      <Async res={res}>
        {(home) => {
          const quiet = !home.has_data ? "add some transactions and your number appears here." : home.learning ? "sofar plans from your last full month of income, so your number appears once a full month of paychecks is in. mark your income in review." : "";
          const open = (owed.data?.receivables ?? []).filter((r) => r.status === "expected" || r.status === "partially_received").reduce((n, r) => n + r.amount - r.received, 0);
          const state = res.offline ? "offline" : home.stale ? "stale" : home.partial ? "partial" : "normal";
          return (
            <>
              {shows("hero") && (
              <div className="hero" role="group" aria-label="safe to spend" data-state={state}>
                <h1>safe to spend this month</h1>
                <strong className="hero-number">{quiet ? "—" : hidden ? <Money cents={home.spend_left} /> : <RollingNumber value={home.spend_left} format={(v) => dollars(Math.round(v))} />}</strong>
                <p>{quiet || (home.spend_left < 0 ? `you are over by ${dollars(-home.spend_left)} this month` : shows("per_day") ? `about ${dollars(home.per_day)} a day` : "")}</p>
                {!quiet && (home.pending_out ?? 0) > 0 && (
                  <p>
                    {dollars(home.pending_out!)} is still pending. about {dollars(home.safe_after_pending ?? 0)} is left once it posts.
                  </p>
                )}
                {!quiet && home.cash_check?.amber && <p>after the bills and card payments coming up, your accounts will have about {dollars(home.cash_check.free)} free, which is less than this number.</p>}
                {!quiet && home.overcommitted > 0 && <p>fixed costs are {dollars(home.overcommitted)} over the plan</p>}
                {home.partial && <p>some accounts are missing earlier data, so this plan is partial.</p>}
                {(home.stale || res.offline) && home.data_as_of && <p>data as of {new Date(home.data_as_of).toLocaleString()}</p>}
                {res.offline && <p>offline. this number was saved {age(res.at)}.</p>}
                {!quiet && (
                  <button className="text-button" onClick={() => setShowWhy((v) => !v)} aria-expanded={showWhy}>
                    {showWhy ? "hide" : "why this number"}
                  </button>
                )}
              </div>
              )}
              {showWhy && shows("hero") && <Why month={home.month} />}
              <Strip home={home} owed={shows("owed") ? open : 0} showPot={shows("pot")} />
              {shows("review_queue") && <Prompt home={home} overspent={!quiet && home.spend_left < 0} />}
              {layout.data && <HomeExtras cards={layout.data.cards} />}
              <button className="text-button" onClick={() => navigate("buy")}>
                should i buy this?
              </button>
            </>
          );
        }}
      </Async>
    </section>
  );
}
