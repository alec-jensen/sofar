import { useState, type CSSProperties } from "react";
import { ArrowRight, ChevronLeft, ChevronRight, CloudOff, RefreshCw } from "lucide-react";
import RollingNumber from "../RollingNumber";
import { usePullToSync } from "../usePullToSync";
import { emitHaptic } from "../motion";
import { age, useResource } from "../data/useResource";
import { post, type CategoryGroup, type Home as HomeData, type Txn } from "../data/client";
import { bump } from "../data/sync";
import { dollars } from "../shell/format";
import { Async, Money, usePrivacy, useToast } from "../app/ui";
import { navigate, type Screen } from "../app/router";
import HomeExtras from "./HomeExtras";
import { TxRow } from "./TxRow";

type Explain = {
  sentences: string[];
  spend_left_lines: { label: string; amount: number }[];
  groups: { kind: string; label: string; total: number }[];
};
type Owed = { receivables: { status: string; amount: number; received: number }[]; held: unknown[]; alerts: unknown[] };
type Conn = { id: string; status: string; stale: boolean; needs_reclaim: boolean; last_ok_at: string | null; last_error: string };
type RecItem = { id: string; kind: string; name: string; amount: number; next_date: string | null; ended_on: string | null };
type Goal = { id: string; name: string; target: number; balance: number; done: boolean; paused: boolean };
type Account = { id: string; name: string; display_name: string; institution: string; kind: string; balance?: number | null };

const monthLabel = (ym: string, long = true) => {
  const [y, m] = ym.split("-").map(Number);
  return new Date(Date.UTC(y, m - 1, 1)).toLocaleDateString("en-US", { month: long ? "long" : "short", year: y === new Date().getFullYear() ? undefined : "numeric", timeZone: "UTC" }).toLowerCase();
};
const shiftMonth = (ym: string, n: number) => {
  const [y, m] = ym.split("-").map(Number);
  return new Date(Date.UTC(y, m - 1 + n, 1)).toISOString().slice(0, 7);
};
const daysLeftIn = (ym: string) => {
  const [y, m] = ym.split("-").map(Number);
  const now = new Date();
  if (now.getFullYear() !== y || now.getMonth() + 1 !== m) return 0;
  return new Date(y, m, 0).getDate() - now.getDate() + 1;
};
const FIXED = ["fund_bills", "fund_subscriptions", "fund_sinking", "fund_tax", "fund_standing"];
const SAVED = ["fund_savings", "fund_goal", "fund_ef", "fund_rebuild"];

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

/** The one prompt at a time: the most useful next thing, never a list of chores. */
function Prompt({ home, overspent }: { home: HomeData; overspent: boolean }) {
  if (overspent)
    return (
      <section className="card quiet-review" aria-label="you are over this month">
        <span>you are over this month. choose where it should come from. nothing is decided for you.</span>
        <button className="button small-button" onClick={() => navigate("cover")}>
          see where it could come from
        </button>
      </section>
    );
  if (home.uncategorized > 0 && home.unreviewed_count === 0)
    return (
      <section className="card quiet-review" aria-label="uncategorized money">
        <span>
          <Money cents={home.uncategorized} /> is waiting for a job.
        </span>
        <button className="button small-button" onClick={() => navigate("uncategorized")}>
          give it one
        </button>
      </section>
    );
  return null;
}

function Tile({ label, value, go }: { label: string; value: number; go: Screen }) {
  return (
    <button className="reference-income" onClick={() => navigate(go)}>
      <span>
        <small>{label}</small>
        <strong>
          <Money cents={value} />
        </strong>
      </span>
      <ArrowRight size={16} aria-hidden="true" />
    </button>
  );
}

export default function Home() {
  const res = useResource<HomeData>("/home");
  const owed = useResource<Owed>("/owed");
  const layout = useResource<{ cards: { kind: string; ref: string; enabled: boolean }[] }>("/dashboard");
  const conns = useResource<{ items: Conn[] }>("/connections");
  const recurring = useResource<{ items: RecItem[] }>("/recurring");
  const goals = useResource<{ items: Goal[] }>("/goals");
  const accts = useResource<{ items: Account[] }>("/accounts");
  const cats = useResource<{ groups: CategoryGroup[] }>("/categories");
  const toast = useToast();
  const { hidden } = usePrivacy();
  const [syncing, setSyncing] = useState(false);
  const [showWhy, setShowWhy] = useState(false);
  const [offset, setOffset] = useState(0);
  const [heroMode, setHeroMode] = useState<"perDay" | "total">(() => {
    try {
      return localStorage.getItem("sofar-hero-mode") === "perDay" ? "perDay" : "total";
    } catch {
      return "total";
    }
  });
  const toggleHero = () => {
    const next = heroMode === "perDay" ? "total" : "perDay";
    setHeroMode(next);
    try {
      localStorage.setItem("sofar-hero-mode", next);
    } catch {
      /* the choice lasts this session */
    }
  };

  const sync = async () => {
    if (syncing) return;
    setSyncing(true);
    try {
      await post("/sync", {});
      toast("synced with simplefin.");
      emitHaptic("success");
    } catch (e) {
      toast((e as Error).message);
      emitHaptic("error");
    } finally {
      setSyncing(false);
      bump();
    }
  };
  const pull = usePullToSync(sync, syncing);

  // the owner chooses what shows (home layout); until it loads, or if it cannot, everything shows
  const shows = (kind: string) => layout.data?.cards.find((c) => c.kind === kind)?.enabled !== false;
  const home = res.data;
  const month = home ? shiftMonth(home.month, offset) : null;
  const periodExplain = useResource<Explain>(month ? `/months/${month}/explain` : null);
  const txns = useResource<{ items: Txn[] }>(month ? `/transactions?month=${month}` : null);
  const groups = cats.data?.groups ?? [];
  const now = new Date();
  const today = now.toLocaleDateString("en-CA");

  const conn = conns.data?.items[0];
  const syncMinutes = conn?.last_ok_at ? Math.max(0, Math.floor((Date.now() - new Date(conn.last_ok_at).getTime()) / 60000)) : null;
  const syncLabel = conn === undefined && conns.data ? "not connected" : syncMinutes === null ? "not synced yet" : syncMinutes < 1 ? "synced just now" : syncMinutes < 60 ? `synced ${syncMinutes} min ago` : `synced ${Math.floor(syncMinutes / 60)} hr ago`;
  const banner = conns.data && conns.data.items.length === 0
    ? { text: "connect your banks to see your first safe-to-spend number.", label: "connect" }
    : conn && (conn.status !== "ok" || conn.needs_reclaim)
      ? { text: `your bank connection needs attention in simplefin${conn.last_error ? `: ${conn.last_error.toLowerCase()}` : ". balances may be out of date."}`, label: "see" }
      : null;

  const upcoming = (recurring.data?.items ?? [])
    .filter((r) => r.kind !== "income" && !r.ended_on && r.next_date && r.next_date >= today)
    .sort((a, b) => (a.next_date ?? "").localeCompare(b.next_date ?? ""))
    .slice(0, 3);
  const goal = (goals.data?.items ?? []).find((g) => !g.done && !g.paused);
  const goalPct = goal && goal.target > 0 ? Math.min(100, (goal.balance / goal.target) * 100) : 0;
  const open = (owed.data?.receivables ?? []).filter((r) => r.status === "expected" || r.status === "partially_received").reduce((n, r) => n + r.amount - r.received, 0);
  const pe = periodExplain.data;
  const groupTotal = (kinds: string[]) => (pe?.groups ?? []).filter((g) => kinds.includes(g.kind));
  const fundSpending = pe?.groups.find((g) => g.kind === "fund_spending")?.total;
  const spent = pe?.groups.find((g) => g.kind === "spend")?.total ?? 0;
  const incomeTotal = pe?.groups.find((g) => g.kind === "income")?.total;
  const isCurrent = offset === 0;
  const shown = (txns.data?.items ?? []).filter((t) => t.reviewed && !t.pending).slice(0, 5);

  return (
    <section className="reference-home" aria-label="home" ref={pull.root} style={{ "--pull-y": `${pull.pull}px` } as CSSProperties}>
      <div className="reference-pull-indicator" aria-hidden="true" style={{ opacity: Math.min(1, pull.pull / 50) }}>
        {syncing ? "syncing…" : pull.pull > 64 ? "release to sync" : "pull to sync"}
      </div>
      <div className="reference-home-top">
        <strong className="reference-mobile-brand">
          sofar<span>.</span>
        </strong>
        <span className="reference-date">{now.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" }).toLowerCase()}</span>
        <button className="reference-sync" data-h="press" type="button" disabled={syncing} onClick={sync}>
          <span className="reference-dot" />
          {syncing ? "syncing…" : syncLabel}
          <RefreshCw data-sync-spin={syncing} size={13} aria-hidden="true" />
        </button>
      </div>
      {banner && (
        <button className="reference-status-banner" data-h="tap" onClick={() => navigate("accounts")}>
          <CloudOff size={16} aria-hidden="true" />
          <span>{banner.text}</span>
          <span className="reference-status-banner-action">
            {banner.label}
            <ArrowRight size={14} aria-hidden="true" />
          </span>
        </button>
      )}
      <Async res={res}>
        {(h) => {
          const quiet = !h.has_data ? "add some transactions and your number appears here." : h.learning ? "sofar plans from your last full month of income, so your number appears once a full month of paychecks is in. mark your income in review." : "";
          const state = res.offline ? "offline" : h.stale ? "stale" : h.partial ? "partial" : "normal";
          const value = heroMode === "perDay" ? h.per_day : h.spend_left;
          const daysLeft = daysLeftIn(h.month);
          return (
            <>
              <div className="reference-home-grid">
                <div className="reference-hero" role={shows("hero") ? "group" : undefined} aria-label={shows("hero") ? "safe to spend" : undefined} data-state={state}>
                  {shows("hero") && (
                    <>
                      <button type="button" className="reference-hero-toggle" data-h="tap" onClick={toggleHero}>
                        <h1 className="reference-hero-label">{heroMode === "perDay" ? "safe to spend today" : "safe to spend this month"}</h1>
                      </button>
                      <strong className="reference-hero-number">{quiet ? "—" : hidden ? <Money cents={value} /> : <RollingNumber value={value} format={(v) => dollars(Math.round(v))} />}</strong>
                      <p className="reference-hero-sub">
                        {quiet ||
                          (h.spend_left < 0 ? (
                            `you are over by ${dollars(-h.spend_left)} this month`
                          ) : heroMode === "perDay" ? (
                            <>
                              <b>{dollars(h.spend_left)}</b> left this month{daysLeft ? ` · ${daysLeft} ${daysLeft === 1 ? "day" : "days"} to go` : ""}
                            </>
                          ) : shows("per_day") ? (
                            <>
                              {`about ${dollars(h.per_day)} a day`}
                              {daysLeft ? <span>{` · ${daysLeft} ${daysLeft === 1 ? "day" : "days"} left`}</span> : null}
                            </>
                          ) : (
                            ""
                          ))}
                      </p>
                      <div className="reference-hero-notes">
                        {!quiet && (h.pending_out ?? 0) > 0 && (
                          <p>
                            {dollars(h.pending_out!)} is still pending. about {dollars(h.safe_after_pending ?? 0)} is left once it posts.
                          </p>
                        )}
                        {!quiet && h.cash_check?.amber && <p>after the bills and card payments coming up, your accounts will have about {dollars(h.cash_check.free)} free, which is less than this number.</p>}
                        {!quiet && h.overcommitted > 0 && <p>fixed costs are {dollars(h.overcommitted)} over the plan</p>}
                        {h.partial && <p>some accounts are missing earlier data, so this plan is partial.</p>}
                        {(h.stale || res.offline) && h.data_as_of && <p>data as of {new Date(h.data_as_of).toLocaleString()}</p>}
                        {res.offline && <p>offline. this number was saved {age(res.at)}.</p>}
                        {!quiet && (
                          <button className="text-button" onClick={() => setShowWhy((v) => !v)} aria-expanded={showWhy}>
                            {showWhy ? "hide" : "why this number"}
                          </button>
                        )}
                      </div>
                      {showWhy && <Why month={h.month} />}
                    </>
                  )}
                  {shows("review_queue") && (
                    <button className="reference-review" onClick={() => navigate("review")} aria-label={`${h.unreviewed_count} to review`}>
                      <span className="reference-review-count">{h.unreviewed_count}</span>
                      <span className="reference-review-copy">
                        <strong>{h.unreviewed_count ? `${h.unreviewed_count} to look at` : "all caught up"}</strong>
                        <small>{h.unreviewed_count ? "most take a second" : "nothing needs your attention"}</small>
                      </span>
                      <span className="reference-review-go">go</span>
                    </button>
                  )}
                  {shows("pot") && h.uncategorized > 0 && <Tile label="uncategorized" value={h.uncategorized} go="uncategorized" />}
                  {shows("owed") && open > 0 && <Tile label="owed to you" value={open} go="owed" />}
                  {h.held_deposits > 0 && <Tile label="held until reviewed" value={h.held_deposits} go="review" />}
                  {incomeTotal !== undefined && isCurrent && (
                    <button className="reference-income" onClick={() => navigate("reports")} aria-label={`income last month ${dollars(incomeTotal)}`}>
                      <span>
                        <small>income, last month</small>
                        <strong>
                          <Money cents={incomeTotal} />
                        </strong>
                      </span>
                    </button>
                  )}
                </div>
                <div className="reference-home-rail">
                  {goal ? (
                    <button className="reference-goal reference-tile" onClick={() => navigate("money")}>
                      <span className="reference-tile-heading">
                        <span>{goal.name}</span>
                        <small>{goalPct >= 100 ? "goal reached" : "on your way"}</small>
                      </span>
                      <span className="reference-goal-number">
                        <strong>
                          <Money cents={goal.balance} />
                        </strong>{" "}
                        of <Money cents={goal.target} />
                      </span>
                      <span className="reference-progress">
                        <i style={{ width: `${goalPct}%` }} />
                      </span>
                    </button>
                  ) : (
                    <button className="reference-goal reference-tile" onClick={() => navigate("money")}>
                      <span className="reference-tile-heading">
                        <span>goals</span>
                        <small>nothing set yet</small>
                      </span>
                      <span className="reference-goal-number">set one when you are ready</span>
                    </button>
                  )}
                  <button className="reference-upcoming reference-tile" onClick={() => navigate("bills")}>
                    <span className="reference-tile-heading">
                      <span>coming up</span>
                      <small>already set aside</small>
                    </span>
                    {upcoming.length ? (
                      upcoming.map((r) => (
                        <span className="reference-bill" key={r.id}>
                          <span>{r.name.toLowerCase()}</span>
                          <span>
                            {new Date(r.next_date + "T12:00:00").toLocaleDateString("en-US", { month: "short", day: "numeric" }).toLowerCase()} · <Money cents={r.amount} />
                          </span>
                        </span>
                      ))
                    ) : (
                      <span className="reference-bill">no bills coming up</span>
                    )}
                  </button>
                  {accts.data && accts.data.items.length > 0 && (
                    <button className="reference-upcoming reference-tile" onClick={() => navigate("accounts")}>
                      <span className="reference-tile-heading">
                        <span>accounts</span>
                        <small>{accts.data.items.length === 1 ? "1 connected" : `${accts.data.items.length} connected`}</small>
                      </span>
                      {accts.data.items.map((a) => (
                        <span className="reference-bill" key={a.id}>
                          <span>{(a.display_name || a.name).toLowerCase()}</span>
                          <span>{a.balance === null || a.balance === undefined ? "no balance yet" : <Money cents={a.balance} exact />}</span>
                        </span>
                      ))}
                    </button>
                  )}
                  <button className="reference-buy-link" onClick={() => navigate("buy")}>
                    <span>
                      <strong>should i buy this?</strong>
                      <small>quick gut-check before you tap pay</small>
                    </span>
                    <span>
                      open <ArrowRight size={14} aria-hidden="true" />
                    </span>
                  </button>
                </div>
              </div>
              <Prompt home={h} overspent={!quiet && h.spend_left < 0} />
              <section className="home-month" aria-label="spending by month">
                <div className="home-month-head">
                  <h2>{isCurrent ? "this month" : monthLabel(month ?? h.month)}</h2>
                  <div className="month-picker">
                    <button type="button" aria-label="previous month" data-h="tick" onClick={() => setOffset((o) => o - 1)}>
                      <ChevronLeft size={16} aria-hidden="true" />
                    </button>
                    <span>{monthLabel(month ?? h.month)}</span>
                    <button type="button" aria-label="next month" data-h="tick" disabled={offset >= 0} onClick={() => setOffset((o) => Math.min(0, o + 1))}>
                      <ChevronRight size={16} aria-hidden="true" />
                    </button>
                  </div>
                </div>
                <div className="home-month-groups">
                  {groupTotal(FIXED).map((g) => (
                    <button key={g.kind} type="button" className="home-month-group" onClick={() => navigate("bills")}>
                      <span className="home-month-group-top">
                        <strong>{g.label}</strong>
                        <span>
                          <Money cents={g.total} /> <small>set aside</small>
                        </span>
                      </span>
                      <span className="reference-progress">
                        <i style={{ width: "100%" }} />
                      </span>
                      <small>planned before safe to spend</small>
                    </button>
                  ))}
                  {fundSpending !== undefined && (
                    <button type="button" className="home-month-group" data-over={spent > fundSpending} onClick={() => navigate("activity")}>
                      <span className="home-month-group-top">
                        <strong>spending</strong>
                        <span>
                          <Money cents={spent} /> <small>of {dollars(fundSpending)}</small>
                        </span>
                      </span>
                      <span className="reference-progress">
                        <i style={{ width: `${fundSpending > 0 ? Math.min(100, (spent / fundSpending) * 100) : spent > 0 ? 100 : 0}%` }} />
                      </span>
                      <small>{isCurrent ? (h.spend_left >= 0 ? `${dollars(h.spend_left)} left` : `${dollars(-h.spend_left)} over`) : "that month"}</small>
                    </button>
                  )}
                  {groupTotal(SAVED).map((g) => (
                    <button key={g.kind} type="button" className="home-month-group" onClick={() => navigate("money")}>
                      <span className="home-month-group-top">
                        <strong>{g.label}</strong>
                        <span>
                          <Money cents={g.total} /> <small>set aside</small>
                        </span>
                      </span>
                      <span className="reference-progress">
                        <i style={{ width: "100%" }} />
                      </span>
                      <small>planned for later</small>
                    </button>
                  ))}
                </div>
                <div className="home-month-recent">
                  <div className="home-month-head">
                    <h3>recent</h3>
                    {shown.length > 0 && (
                      <button type="button" className="text-button" onClick={() => navigate("activity")}>
                        see all
                        <ArrowRight size={14} aria-hidden="true" />
                      </button>
                    )}
                  </div>
                  {shown.length ? (
                    <div className="history-day-card">
                      {shown.map((t) => (
                        <TxRow key={t.id} t={t} groups={groups} />
                      ))}
                    </div>
                  ) : (
                    <p className="footnote">no confirmed transactions in {monthLabel(month ?? h.month)}.</p>
                  )}
                </div>
              </section>
              {layout.data && (
                <div className="home-extras">
                  <HomeExtras cards={layout.data.cards} />
                </div>
              )}
            </>
          );
        }}
      </Async>
      <p className="reference-home-note">your daily guide uses this month’s plan, minus what you have spent so far. it isn’t your account balance.</p>
    </section>
  );
}
