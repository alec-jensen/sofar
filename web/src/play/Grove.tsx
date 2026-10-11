import { useState } from "react";
import { post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Chip, Empty, Page, usePrivacy, useToast } from "../app/ui";
import { reducedMotion } from "../motion";
import { GroveArt, type GroveData } from "./GroveArt";
import { PLAY } from "./copy";

type Quest = { kind: string; title: string; state: string; user_defined: boolean };
type Award = { key: string; family: string; title: string; evidence: string; secret: boolean };
export type Settings = {
  level: "off" | "quiet" | "full";
  components: Record<string, boolean>;
  intensity: number;
  taper: boolean;
  notifications: boolean;
  tended_week_days: number;
  rest_until: string | null;
};
type Overview = {
  level: string;
  settings: Settings;
  growth?: number;
  streak?: { streak: number; longest: number; freezes: number; tended_weeks: number };
  week?: { start: string; tended_days: number; needed: number; resting: boolean; text: string };
  quests?: Quest[];
  awards?: Award[];
  fluency?: { tier: string; text: string; first_pass_accuracy: number; caught: number };
  grove?: GroveData;
  text?: string;
  backfill_available?: boolean;
};

/** Celebration size from the dial: none at 0 or when the device asks for reduced motion. */
export function celebrationLevel(intensity: number): number {
  return reducedMotion() ? 0 : intensity;
}

export default function Grove() {
  const res = useResource<Overview>("/play");
  const { hidden } = usePrivacy();
  const toast = useToast();
  const [own, setOwn] = useState("");
  return (
    <Page title={PLAY.title}>
      <Async res={res}>
        {(o) =>
          o.level === "off" ? (
            <Empty title={PLAY.title}>{o.text ?? PLAY.off}</Empty>
          ) : (
            <>
              {o.grove && <GroveArt g={o.grove} animate={celebrationLevel(o.settings.intensity) > 0} hideAmounts={hidden} />}
              {o.grove && <p className="muted">{o.grove.description}</p>}
              {o.grove && (
                <p>
                  {PLAY.level} {o.grove.level + 1}, {o.grove.level_name}
                  {o.grove.next_level_at ? ` · ${o.grove.growth} of ${o.grove.next_level_at}` : ""}
                </p>
              )}
              {o.week && (
                <Card title={PLAY.week}>
                  <p>{o.week.text}</p>
                  <p className="muted">
                    {o.week.tended_days} of {o.week.needed} days
                  </p>
                </Card>
              )}
              {o.fluency && (
                <Card title={PLAY.fluency}>
                  <p>{o.fluency.text}</p>
                  {o.fluency.first_pass_accuracy >= 0 && <p className="muted">right {o.fluency.first_pass_accuracy} percent of the time this month</p>}
                </Card>
              )}
              {o.backfill_available && <Backfill />}
              {o.settings.components?.recap && <SeasonCard />}
              {o.quests && (
                <Card title={PLAY.quests}>
                  {o.quests.length === 0 ? (
                    <p className="muted">{PLAY.noQuests}</p>
                  ) : (
                    <ul className="list">
                      {o.quests.map((q) => (
                        <li key={q.kind}>
                          <span className="grow">{q.title}</span>
                          {q.state === "done" ? (
                            <span className="muted">{PLAY.done}</span>
                          ) : q.user_defined ? (
                            <button
                              className="text-button"
                              onClick={async () => {
                                await post(`/play/challenges/${encodeURIComponent(q.kind)}/done`, {});
                                bump();
                              }}
                            >
                              {PLAY.done}
                            </button>
                          ) : null}
                        </li>
                      ))}
                    </ul>
                  )}
                  <form
                    className="row"
                    onSubmit={async (e) => {
                      e.preventDefault();
                      if (!own.trim()) return;
                      await post("/play/challenges", { title: own.trim() });
                      setOwn("");
                      toast("added");
                      bump();
                    }}
                  >
                    <input className="grow" aria-label={PLAY.ownChallenge} placeholder={PLAY.ownChallengeHint} value={own} onChange={(e) => setOwn(e.target.value)} maxLength={80} />
                    <button className="button">add</button>
                  </form>
                </Card>
              )}
              {o.awards && (
                <Card title={PLAY.awards}>
                  {o.awards.length === 0 ? (
                    <p className="muted">{PLAY.noAwards}</p>
                  ) : (
                    <ul className="list">
                      {o.awards.map((a) => (
                        <li key={a.key}>
                          <div className="grow">
                            <b>{a.title}</b>
                            <p className="muted">{a.evidence}</p>
                          </div>
                        </li>
                      ))}
                    </ul>
                  )}
                </Card>
              )}
            </>
          )
        }
      </Async>
    </Page>
  );
}

function Backfill() {
  const toast = useToast();
  const [err, setErr] = useState("");
  return (
    <Card title={PLAY.backfillTitle}>
      <p>{PLAY.backfillBody}</p>
      {err && <p className="state state-error" role="alert">{err}</p>}
      <button
        className="button"
        onClick={async () => {
          try {
            const out = await post<{ granted: string[] }>("/play/backfill", { confirm: true });
            toast(`${PLAY.backfillDone}: ${out.granted.length}`);
            bump();
          } catch (x) {
            setErr(x instanceof Error ? x.message : "that did not work.");
          }
        }}
      >
        {PLAY.backfillGo}
      </button>
    </Card>
  );
}

type SeasonData = { month: string; weeks_tended: number; accuracy_now: number; accuracy_before: number; goals_advanced: number; wins: string[]; next: string; lines: string[] };

const lastMonth = () => {
  const d = new Date();
  d.setDate(1);
  d.setMonth(d.getMonth() - 1);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}`;
};

/** Last month as a season: what grew, in words with no amounts, and a picture to keep. */
function SeasonCard() {
  const month = lastMonth();
  const res = useResource<SeasonData>(`/play/season/${month}`);
  const [hide, setHide] = useState(false);
  if (hide) return null;
  return (
    <Async res={res}>
      {(se) => (
        <Card title={`${PLAY.season}: ${se.month}`}>
          <ul className="list">
            {se.lines.map((l) => (
              <li key={l}>{l}</li>
            ))}
          </ul>
          {se.wins.length > 0 && <p>
              {PLAY.earned}: {se.wins.join(", ")}
            </p>}
          <p className="muted">{se.next}</p>
          <div className="row">
            <a className="button" href={`/api/v1/play/season/${month}/image.svg`} target="_blank" rel="noreferrer">
              {PLAY.seasonShare}
            </a>
            <button className="text-button" onClick={() => setHide(true)}>
              {PLAY.skip}
            </button>
          </div>
        </Card>
      )}
    </Async>
  );
}

/** The dial: off, quiet or full, with the celebration size, taper, notifications, rest and reset. */
export function PlayDial() {
  const res = useResource<Overview>("/play");
  const toast = useToast();
  const [confirming, setConfirming] = useState(false);
  const save = async (s: Settings) => {
    await put("/play/settings", s);
    bump();
  };
  return (
    <Card title={PLAY.dial}>
      <Async res={res}>
        {(o) => {
          const s = o.settings;
          return (
            <div className="stack">
              <div className="chips" role="group" aria-label={PLAY.dial}>
                {(["off", "quiet", "full"] as const).map((l) => (
                  <Chip key={l} on={s.level === l} onClick={() => save({ ...s, level: l })}>
                    {l === "off" ? PLAY.dialOff : l === "quiet" ? PLAY.dialQuiet : PLAY.dialFull}
                  </Chip>
                ))}
              </div>
              {s.level !== "off" && (
                <>
                  <label className="field">
                    {PLAY.intensity}
                    <input type="range" min={0} max={3} value={s.intensity} onChange={(e) => save({ ...s, intensity: Number(e.target.value) })} />
                  </label>
                  <label className="check">
                    <input type="checkbox" checked={s.taper} onChange={(e) => save({ ...s, taper: e.target.checked })} />
                    {PLAY.taper}
                  </label>
                  <label className="check">
                    <input type="checkbox" checked={s.notifications} onChange={(e) => save({ ...s, notifications: e.target.checked })} />
                    {PLAY.notifications}
                  </label>
                  <label className="field">
                    {PLAY.rest}
                    <input type="date" value={s.rest_until ?? ""} onChange={(e) => save({ ...s, rest_until: e.target.value || null })} />
                  </label>
                  <p className="muted">{PLAY.restHint}</p>
                  {confirming ? (
                    <div className="stack">
                      <p className="muted">{PLAY.resetHint}</p>
                      <button
                        className="button"
                        onClick={async () => {
                          await post("/play/reset", { confirm: true });
                          setConfirming(false);
                          toast("the grove was reset");
                          bump();
                        }}
                      >
                        {PLAY.resetConfirm}
                      </button>
                    </div>
                  ) : (
                    <button className="text-button" onClick={() => setConfirming(true)}>
                      {PLAY.reset}
                    </button>
                  )}
                </>
              )}
            </div>
          );
        }}
      </Async>
    </Card>
  );
}
