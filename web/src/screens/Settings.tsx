import { PlayDial } from "../play/Grove";
import { useEffect, useState } from "react";
import { useResource } from "../data/useResource";
import { post, put } from "../data/client";
import { bump } from "../data/sync";
import { api, type AuthStatus } from "../shell/api";
import { NewRecoveryCodes, PasswordForm, RecoveryCodes, TOTPDisable, TOTPFlow } from "../shell/Security";
import { Async, Card, Money, Page, Segmented, usePrivacy, useToast } from "../app/ui";
import { toCents } from "./Money";
import { getLock, setLock } from "../app/lock";
import { getTheme, setTheme, type Theme } from "../app/theme";
import { setHapticsPref, setMotionPref, usePrefs } from "../app/prefs";
import { emitHaptic } from "../motion";
import { dollars } from "../shell/format";

type Prefs = { reminder_hour: number; quiet_from: number; quiet_to: number; enabled: boolean; away_days: number; alerts: boolean };
type Savings = { fixed: number; basis_points: number; use_basis_points: boolean };
type Panel = null | "totp" | "totp-off" | "new-codes" | "password" | { codes: string[] };

function Notifications() {
  const res = useResource<Prefs>("/settings/notifications");
  const toast = useToast();
  const [p, setP] = useState<Prefs | null>(null);
  useEffect(() => {
    if (res.data) setP(res.data);
  }, [res.data]);
  const hours = Array.from({ length: 24 }, (_, h) => h);
  const hourLabel = (h: number) => `${((h + 11) % 12) + 1}${h < 12 ? "am" : "pm"}`;
  return (
    <Card title="notifications">
      <Async res={res}>
        {() =>
          p && (
            <div className="stack">
              <label className="check">
                <input type="checkbox" checked={p.enabled} onChange={(e) => setP({ ...p, enabled: e.target.checked })} /> a daily reminder to review
              </label>
              <label className="field">
                remind me at
                <select value={p.reminder_hour} onChange={(e) => setP({ ...p, reminder_hour: Number(e.target.value) })}>
                  {hours.map((h) => (
                    <option key={h} value={h}>
                      {hourLabel(h)}
                    </option>
                  ))}
                </select>
              </label>
              <div className="row">
                <label className="field grow">
                  quiet from
                  <select value={p.quiet_from} onChange={(e) => setP({ ...p, quiet_from: Number(e.target.value) })}>
                    {hours.map((h) => (
                      <option key={h} value={h}>
                        {hourLabel(h)}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="field grow">
                  until
                  <select value={p.quiet_to} onChange={(e) => setP({ ...p, quiet_to: Number(e.target.value) })}>
                    {hours.map((h) => (
                      <option key={h} value={h}>
                        {hourLabel(h)}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              <label className="check">
                <input type="checkbox" checked={p.alerts} onChange={(e) => setP({ ...p, alerts: e.target.checked })} /> tell me about overspending and connection problems
              </label>
              <p className="muted">at most one reminder a day. after {p.away_days} days away you get one weekly digest instead.</p>
              <p className="muted">on an iphone, notifications only work after you add sofar to the home screen (share, then add to home screen).</p>
              <button
                className="button"
                onClick={async () => {
                  await put("/settings/notifications", p);
                  toast("saved");
                  bump();
                }}
              >
                save
              </button>
            </div>
          )
        }
      </Async>
    </Card>
  );
}

function Budget() {
  const sv = useResource<Savings>("/settings/savings");
  const toast = useToast();
  const [fixed, setFixed] = useState("");
  const [pct, setPct] = useState("");
  const [mode, setMode] = useState<"fixed" | "percent">("fixed");
  useEffect(() => {
    if (!sv.data) return;
    setMode(sv.data.use_basis_points ? "percent" : "fixed");
    setFixed(String(sv.data.fixed / 100));
    setPct(String(sv.data.basis_points / 100));
  }, [sv.data]);
  return (
    <Card title="saving">
      <Async res={sv}>
        {(s) => (
          <div className="stack">
            <p className="muted">
              now: {s.use_basis_points ? `${s.basis_points / 100}% of the plan` : dollars(s.fixed) + " a month"}. changes start with the current month.
            </p>
            <div className="chips" role="radiogroup" aria-label="how to save">
              <button className={"chip" + (mode === "fixed" ? " chip-on" : "")} aria-pressed={mode === "fixed"} onClick={() => setMode("fixed")}>
                a fixed amount
              </button>
              <button className={"chip" + (mode === "percent" ? " chip-on" : "")} aria-pressed={mode === "percent"} onClick={() => setMode("percent")}>
                a percent
              </button>
            </div>
            {mode === "fixed" ? (
              <label className="field">
                dollars a month
                <input type="text" inputMode="decimal" value={fixed} onChange={(e) => setFixed(e.target.value)} />
              </label>
            ) : (
              <label className="field">
                percent of the plan
                <input type="text" inputMode="decimal" value={pct} onChange={(e) => setPct(e.target.value)} />
              </label>
            )}
            <button
              className="button"
              onClick={async () => {
                await put("/settings/savings", { fixed: mode === "fixed" ? toCents(fixed) : 0, basis_points: mode === "percent" ? Math.round(Number(pct) * 100) : 0, use_basis_points: mode === "percent" });
                toast("saved");
                bump();
              }}
            >
              save
            </button>
          </div>
        )}
      </Async>
    </Card>
  );
}

export default function Settings({ status, onChanged }: { status: AuthStatus; onChanged: () => void }) {
  const [panel, setPanel] = useState<Panel>(null);
  const { hidden, set } = usePrivacy();
  const [theme, setT] = useState<Theme>(getTheme);
  const prefs = usePrefs();
  const [lock, setL] = useState(getLock);
  const [pin, setPin] = useState("");
  const done = () => {
    setPanel(null);
    onChanged();
  };
  return (
    <Page title="settings">
      <Budget />
      <Notifications />
      <PlayDial />
      <Card title="appearance and privacy">
        <div className="setting-line">
          <div>
            <strong>motion</strong>
            <p>springy movement when you tap, swipe, and open a sheet. your device’s reduced-motion setting takes precedence.</p>
          </div>
          <Segmented
            label="motion style"
            value={prefs.motion === "off" ? "off" : "on"}
            options={[
              { id: "on", label: "on" },
              { id: "off", label: "off" },
            ]}
            onChange={(v) => setMotionPref(v === "on" ? "expressive" : "off")}
          />
        </div>
        <div className="setting-line">
          <div>
            <strong>touch feedback</strong>
            <p>distinct pulses for presses, choices, swipes, sheets, and confirmations on supported devices. visual ripples show feedback elsewhere.</p>
          </div>
          <span className="setting-actions">
            <button className="button small-button" type="button" data-h="success" disabled={!prefs.haptics} aria-label="test touch feedback">
              feel it
            </button>
            <div className="segmented" role="radiogroup" aria-label="touch feedback" data-active={prefs.haptics ? 0 : 1}>
              <button
                type="button"
                role="radio"
                aria-checked={prefs.haptics}
                data-h="manual"
                className={prefs.haptics ? "active" : ""}
                onClick={(e) => {
                  if (prefs.haptics) return;
                  setHapticsPref(true);
                  emitHaptic("toggle", { x: e.clientX, y: e.clientY });
                }}
              >
                on
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={!prefs.haptics}
                data-h="manual"
                className={!prefs.haptics ? "active" : ""}
                onClick={(e) => {
                  if (!prefs.haptics) return;
                  emitHaptic("toggleOff", { x: e.clientX, y: e.clientY });
                  setHapticsPref(false);
                }}
              >
                off
              </button>
            </div>
          </span>
        </div>
        <div className="stack">
          <label className="field">
            theme
            <select
              value={theme}
              onChange={(e) => {
                setT(e.target.value as Theme);
                setTheme(e.target.value as Theme);
              }}
            >
              <option value="system">follow my device</option>
              <option value="light">light</option>
              <option value="dark">dark</option>
            </select>
          </label>
          <label className="check">
            <input type="checkbox" checked={hidden} onChange={(e) => set(e.target.checked)} /> hide amounts until tapped
          </label>
          <label className="check">
            <input
              type="checkbox"
              checked={lock.enabled}
              onChange={(e) => {
                if (e.target.checked && pin.length < 4) return;
                setL(setLock(e.target.checked ? pin : null));
              }}
            />{" "}
            lock the app when it comes back from the background
          </label>
          {!lock.enabled && <input type="password" inputMode="numeric" placeholder="choose a pin of 4 or more digits" aria-label="pin" value={pin} onChange={(e) => setPin(e.target.value.replace(/\D/g, ""))} />}
        </div>
      </Card>
      <Card title="your data">
        <p className="muted">everything stays on your own server. export and encrypted backup arrive with the backup tools.</p>
      </Card>
      <Card title="security">
        {panel === null && (
          <ul className="list">
            {status.totpEnabled ? (
              <>
                <li>
                  <button className="button" onClick={() => setPanel("new-codes")}>
                    make new recovery codes
                  </button>
                </li>
                <li>
                  <button className="button" onClick={() => setPanel("totp-off")}>
                    turn off two-step verification
                  </button>
                </li>
              </>
            ) : (
              <li>
                <button className="button" onClick={() => setPanel("totp")}>
                  set up two-step verification
                </button>
              </li>
            )}
            <li>
              <button className="button" onClick={() => setPanel("password")}>
                change password
              </button>
            </li>
            <li>
              <button
                className="button"
                onClick={async () => {
                  await api("/auth/logout", {}).catch(() => {});
                  onChanged();
                }}
              >
                sign out
              </button>
            </li>
          </ul>
        )}
        {panel === "totp" && (
          <TOTPFlow
            onDone={(codes) => {
              setPanel({ codes });
              onChanged();
            }}
          />
        )}
        {panel === "totp-off" && <TOTPDisable onDone={done} />}
        {panel === "new-codes" && <NewRecoveryCodes onDone={(codes) => setPanel({ codes })} />}
        {panel === "password" && <PasswordForm onDone={done} />}
        {panel !== null && typeof panel === "object" && <RecoveryCodes codes={panel.codes} onDone={done} />}
        {typeof panel === "string" && (
          <button className="text-button" onClick={() => setPanel(null)}>
            cancel
          </button>
        )}
      </Card>
    </Page>
  );
}

export { Money, post };
