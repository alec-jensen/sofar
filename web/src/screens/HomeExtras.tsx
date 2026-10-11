import { useResource } from "../data/useResource";
import { Async, Card, Money } from "../app/ui";
import { navigate } from "../app/router";
import InsightFeed from "./InsightFeed";

type CardCfg = { kind: string; ref: string; enabled: boolean };
type Goal = { id: string; name: string; target: number; balance: number; done: boolean; paused: boolean };

function NetWorthCard() {
  const res = useResource<{ total: number; home_currency: string }>("/net-worth");
  return (
    <Card title="net worth">
      <Async res={res}>
        {(d) => (
          <button className="text-button" onClick={() => navigate("networth")}>
            <Money cents={d.total} /> <span className="muted">{d.home_currency}</span>
          </button>
        )}
      </Async>
    </Card>
  );
}

function GoalsCard() {
  const res = useResource<{ items: Goal[] }>("/goals");
  return (
    <Async res={res} empty={(d) => d.items.filter((g) => !g.done).length === 0 && false}>
      {(d) => {
        const open = d.items.filter((g) => !g.done && !g.paused);
        if (open.length === 0) return null;
        return (
          <Card title="goals">
            <ul className="list">
              {open.slice(0, 4).map((g) => (
                <li key={g.id}>
                  <span className="grow">{g.name}</span>
                  <span>{g.target > 0 ? Math.min(100, Math.round((g.balance / g.target) * 100)) : 0}%</span>
                </li>
              ))}
            </ul>
            <button className="text-button" onClick={() => navigate("money")}>
              all goals
            </button>
          </Card>
        );
      }}
    </Async>
  );
}

const LINKS: Record<string, [string, Parameters<typeof navigate>[0]]> = {
  timeline: ["cash timeline", "money"],
  emergency_fund: ["emergency fund", "money"],
  discretionary: ["discretionary", "money"],
  view: ["a saved search", "search"],
  report: ["a saved report", "reports"],
};

/**
 * The cards the owner added to the home layout beyond the always-useful ones. The hero, the per-day line, the
 * uncategorized pot, the review prompt and what is owed are drawn by the home screen itself and follow the same layout.
 */
export default function HomeExtras({ cards }: { cards: CardCfg[] }) {
  const on = cards.filter((c) => c.enabled);
  return (
    <>
      {on.map((c) => {
        const k = c.kind + c.ref;
        switch (c.kind) {
          case "net_worth":
            return <NetWorthCard key={k} />;
          case "goals":
            return <GoalsCard key={k} />;
          case "insights":
            return <InsightFeed key={k} />;
          default: {
            const l = LINKS[c.kind];
            return l ? (
              <button key={k} className="button" style={{ inlineSize: "100%", textAlign: "start" }} onClick={() => navigate(l[1], c.kind === "view" ? encodeURIComponent(c.ref) : "")}>
                {l[0]}
              </button>
            ) : null;
          }
        }
      })}
    </>
  );
}
