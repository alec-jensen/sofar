import { useEffect, useState } from "react";
import { put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Page, useToast } from "../app/ui";

type CardCfg = { kind: string; ref: string; enabled: boolean };

const LABEL: Record<string, string> = {
  hero: "safe to spend",
  per_day: "per day",
  pot: "uncategorized",
  timeline: "cash timeline",
  review_queue: "review queue",
  insights: "worth a look",
  goals: "goals",
  emergency_fund: "emergency fund",
  discretionary: "discretionary",
  owed: "owed to you",
  net_worth: "net worth",
  view: "a saved search",
  report: "a saved report",
};

/** Which cards the home screen shows, and in what order. Changing it changes the layout and nothing else. */
export default function Dashboard() {
  const res = useResource<{ cards: CardCfg[]; kinds: string[] }>("/dashboard");
  const toast = useToast();
  const [cards, setCards] = useState<CardCfg[] | null>(null);
  useEffect(() => {
    if (res.data) setCards(res.data.cards);
  }, [res.data]);
  const move = (i: number, d: number) => {
    if (!cards) return;
    const j = i + d;
    if (j < 0 || j >= cards.length) return;
    const next = [...cards];
    [next[i], next[j]] = [next[j], next[i]];
    setCards(next);
  };
  return (
    <Page title="home layout">
      <p className="muted">choose what the home screen shows and in what order. this is only the layout: no number changes.</p>
      <Async res={res}>
        {() =>
          cards && (
            <Card>
              <ul className="list">
                {cards.map((c, i) => (
                  <li key={c.kind + c.ref}>
                    <label className="check grow">
                      <input type="checkbox" checked={c.enabled} onChange={(e) => setCards(cards.map((x, j) => (j === i ? { ...x, enabled: e.target.checked } : x)))} /> {LABEL[c.kind] ?? c.kind}
                      {c.ref ? <span className="muted"> ({c.ref})</span> : null}
                    </label>
                    <button className="button" aria-label={`move ${LABEL[c.kind] ?? c.kind} up`} disabled={i === 0} onClick={() => move(i, -1)}>
                      up
                    </button>
                    <button className="button" aria-label={`move ${LABEL[c.kind] ?? c.kind} down`} disabled={i === cards.length - 1} onClick={() => move(i, 1)}>
                      down
                    </button>
                  </li>
                ))}
              </ul>
              <button
                className="button button-primary"
                onClick={async () => {
                  await put("/dashboard", { cards });
                  toast("saved");
                  bump();
                }}
              >
                save layout
              </button>
            </Card>
          )
        }
      </Async>
    </Page>
  );
}
