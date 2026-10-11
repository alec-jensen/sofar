import { post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card } from "../app/ui";
import { navigate } from "../app/router";

type Insight = { key: string; kind: string; title: string; body: string; why: string };

/** The few things worth noticing this month, each with why it was picked and a way to quiet it. Nothing here changes a number. */
export default function InsightFeed() {
  const res = useResource<{ insights: Insight[] }>("/insights");
  return (
    <Card title="worth a look">
      <Async res={res} empty={(d) => d.insights.length === 0 && "nothing stands out right now"}>
        {(d) => (
          <ul className="list stack-list">
            {d.insights.map((i) => (
              <li key={i.key}>
                <b>{i.title}</b>
                <span>{i.body}</span>
                <details>
                  <summary>why am i seeing this</summary>
                  <p className="muted">{i.why}</p>
                </details>
                <div className="row">
                  <button
                    className="button"
                    onClick={async () => {
                      await post("/insights/snooze", { key: i.key, days: 14 });
                      bump();
                    }}
                  >
                    not now
                  </button>
                  <button
                    className="button"
                    onClick={async () => {
                      await post("/insights/dismiss", { key: i.key });
                      bump();
                    }}
                  >
                    not useful
                  </button>
                  {i.kind === "subscription_creep" && (
                    <button className="button" onClick={() => navigate("subs")}>
                      see subscriptions
                    </button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Async>
    </Card>
  );
}
