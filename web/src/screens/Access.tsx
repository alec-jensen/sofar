import { useState } from "react";
import { ApiError, del, patch, post } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { useStepUp } from "../app/stepup";
import { Async, Card, Page, Status, useToast } from "../app/ui";
import { createPasskey, type CreationOptions } from "../shell/webauthn";
import { Assistant, SingleSignOn } from "./AssistantSso";

type Token = { id: string; name: string; prefix: string; scopes: string[]; rate_per_min: number; expires_at: string | null; last_used_at: string | null; created_at: string };
type Hook = { id: string; name: string; url: string; events: string[]; allow_private: boolean; enabled: boolean };
type Delivery = { id: number; event: string; state: string; attempts: number; last_status: number | null; last_error: string; created_at: string };
type Passkey = { id: string; label: string; created_at: string; last_used_at: string | null };
type Session = { id: string; created_at: string; last_seen_at: string; user_agent: string; ip_hint: string; current: boolean };
type Login = { at: string; kind: string; new_device: boolean; user_agent?: string; ip_hint?: string };
type Audit = { id: number; at: string; actor: string; action: string };

const when = (s: string | null) => (s ? new Date(s).toLocaleString() : "never");
const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error && e.message !== "cancelled" ? e.message : "");

/** A secret the server shows once. It stays on screen until the owner says they have it. */
function ShownOnce({ title, secret, onDone }: { title: string; secret: string; onDone: () => void }) {
  return (
    <Card title={title} tone="warn">
      <p className="muted">this is the only time it is shown. copy it somewhere safe.</p>
      <p>
        <code className="secret" aria-label="the secret">
          {secret}
        </code>
      </p>
      <div className="row">
        <button className="button" onClick={() => navigator.clipboard?.writeText(secret).catch(() => {})}>
          copy
        </button>
        <button className="button button-primary" onClick={onDone}>
          i have it
        </button>
      </div>
    </Card>
  );
}

function Tokens() {
  const res = useResource<{ items: Token[] }>("/tokens");
  const run = useStepUp();
  const toast = useToast();
  const [name, setName] = useState("");
  const [scope, setScope] = useState("read");
  const [days, setDays] = useState("90");
  const [shown, setShown] = useState("");
  const [err, setErr] = useState("");
  return (
    <Card title="api tokens">
      <p className="muted">a token lets a script read, or read and change, parts of sofar. it can never reach settings, backups, exports or other tokens.</p>
      {shown && <ShownOnce title="your new token" secret={shown} onDone={() => setShown("")} />}
      <Async res={res} empty={(d) => d.items.length === 0 && "no tokens yet"}>
        {(d) => (
          <ul className="list">
            {d.items.map((t) => (
              <li key={t.id} className="row">
                <div className="grow">
                  <b>{t.name}</b> <span className="muted">{t.prefix}…</span>
                  <div className="muted">
                    {t.scopes.join(", ")} · {t.rate_per_min} a minute · last used {when(t.last_used_at)}
                    {t.expires_at ? ` · expires ${when(t.expires_at)}` : ""}
                  </div>
                </div>
                <button
                  className="button"
                  onClick={async () => {
                    await del(`/tokens/${t.id}`);
                    toast("token revoked");
                    bump();
                  }}
                >
                  revoke
                </button>
              </li>
            ))}
          </ul>
        )}
      </Async>
      <form
        className="stack"
        onSubmit={async (e) => {
          e.preventDefault();
          setErr("");
          try {
            const out = await run(() => post<{ token: string }>("/tokens", { name, scopes: [scope], expires_in_days: Number(days) || 0 }));
            setShown(out.token);
            setName("");
            bump();
          } catch (x) {
            setErr(errText(x));
          }
        }}
      >
        <h3>make a token</h3>
        <label className="field">
          name
          <input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} />
        </label>
        <label className="field">
          what it can do
          <select value={scope} onChange={(e) => setScope(e.target.value)}>
            <option value="read">read everything it is allowed to</option>
            <option value="write">read and change</option>
            <option value="read:glance">read the glance only</option>
            <option value="read:mcp">read through the assistant protocol</option>
          </select>
        </label>
        <label className="field">
          expires after (days, 0 for never)
          <input inputMode="numeric" value={days} onChange={(e) => setDays(e.target.value.replace(/\D/g, ""))} />
        </label>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
        <button className="button button-primary" disabled={!name.trim()}>
          make token
        </button>
      </form>
    </Card>
  );
}

function Deliveries({ id }: { id: string }) {
  const res = useResource<{ items: Delivery[] }>(`/webhooks/${id}/deliveries`);
  const toast = useToast();
  return (
    <Async res={res} empty={(d) => d.items.length === 0 && "nothing sent yet"}>
      {(d) => (
        <ul className="list">
          {d.items.map((x) => (
            <li key={x.id} className="row">
              <span className="grow">
                {x.event} · {when(x.created_at)} · {x.attempts} {x.attempts === 1 ? "try" : "tries"}
                {x.last_error ? ` · ${x.last_error}` : ""}
              </span>
              <Status kind={x.state === "delivered" ? "ok" : x.state === "failed" ? "bad" : "warn"}>{x.state}</Status>
              {x.state !== "delivered" && (
                <button
                  className="button"
                  onClick={async () => {
                    await post(`/webhooks/deliveries/${x.id}/replay`, {});
                    toast("queued to send again");
                    bump();
                  }}
                >
                  send again
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
    </Async>
  );
}

function Webhooks() {
  const res = useResource<{ items: Hook[]; events: string[] }>("/webhooks");
  const run = useStepUp();
  const toast = useToast();
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [events, setEvents] = useState<string[]>([]);
  const [priv, setPriv] = useState(false);
  const [shown, setShown] = useState("");
  const [open, setOpen] = useState("");
  const [err, setErr] = useState("");
  return (
    <Card title="webhooks">
      <p className="muted">sofar tells a web address when something happens, with ids and counts only, never amounts or names. each message is signed so you can check it came from here.</p>
      {shown && <ShownOnce title="the signing secret" secret={shown} onDone={() => setShown("")} />}
      <Async res={res} empty={(d) => d.items.length === 0 && "no webhooks yet"}>
        {(d) => (
          <>
            <ul className="list stack-list">
              {d.items.map((h) => (
                <li key={h.id}>
                  <div className="row">
                    <div className="grow">
                      <b>{h.name}</b>
                      <div className="muted">
                        {h.url} · {h.events.join(", ")}
                      </div>
                    </div>
                    <label className="check">
                      <input
                        type="checkbox"
                        checked={h.enabled}
                        onChange={async (e) => {
                          await patch(`/webhooks/${h.id}`, { enabled: e.target.checked });
                          bump();
                        }}
                      />
                      on
                    </label>
                  </div>
                  <div className="row">
                    <button
                      className="button"
                      onClick={async () => {
                        try {
                          await post(`/webhooks/${h.id}/test`, {});
                          toast("test sent");
                        } catch (x) {
                          toast(errText(x) || "the test did not go through");
                        }
                      }}
                    >
                      send a test
                    </button>
                    <button className="button" onClick={() => setOpen(open === h.id ? "" : h.id)} aria-expanded={open === h.id}>
                      what was sent
                    </button>
                    <button
                      className="button"
                      onClick={async () => {
                        await del(`/webhooks/${h.id}`);
                        bump();
                      }}
                    >
                      delete
                    </button>
                  </div>
                  {open === h.id && <Deliveries id={h.id} />}
                </li>
              ))}
            </ul>
            <form
              className="stack"
              onSubmit={async (e) => {
                e.preventDefault();
                setErr("");
                try {
                  const out = await run(() => post<{ secret: string }>("/webhooks", { name, url, events, allow_private: priv }));
                  setShown(out.secret);
                  setName("");
                  setUrl("");
                  setEvents([]);
                  bump();
                } catch (x) {
                  setErr(errText(x));
                }
              }}
            >
              <h3>add a webhook</h3>
              <label className="field">
                name
                <input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} />
              </label>
              <label className="field">
                address
                <input type="url" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://" />
              </label>
              <fieldset className="stack">
                <legend>tell it about</legend>
                {d.events.map((ev) => (
                  <label className="check" key={ev}>
                    <input type="checkbox" checked={events.includes(ev)} onChange={(e) => setEvents(e.target.checked ? [...events, ev] : events.filter((x) => x !== ev))} />
                    {ev.replace(/[._]/g, " ")}
                  </label>
                ))}
              </fieldset>
              <label className="check">
                <input type="checkbox" checked={priv} onChange={(e) => setPriv(e.target.checked)} /> it is on my own network (allow a private address)
              </label>
              {err && (
                <p className="state state-error" role="alert">
                  {err}
                </p>
              )}
              <button className="button button-primary" disabled={!name.trim() || !url || events.length === 0}>
                add webhook
              </button>
            </form>
          </>
        )}
      </Async>
    </Card>
  );
}

function Passkeys() {
  const res = useResource<{ items: Passkey[] }>("/passkeys");
  const run = useStepUp();
  const toast = useToast();
  const [label, setLabel] = useState("");
  const [err, setErr] = useState("");
  const supported = typeof window !== "undefined" && "credentials" in navigator && "PublicKeyCredential" in window;
  return (
    <Card title="passkeys">
      <p className="muted">sign in with your fingerprint, face or a security key instead of a password and code. a passkey always asks the device to unlock first.</p>
      <Async res={res} empty={(d) => d.items.length === 0 && "no passkeys yet"}>
        {(d) => (
          <ul className="list">
            {d.items.map((p) => (
              <li key={p.id} className="row">
                <div className="grow">
                  <b>{p.label || "passkey"}</b>
                  <div className="muted">added {when(p.created_at)} · last used {when(p.last_used_at)}</div>
                </div>
                <button
                  className="button"
                  onClick={async () => {
                    try {
                      await run(() => del(`/passkeys/${encodeURIComponent(p.id)}`));
                      bump();
                    } catch (x) {
                      setErr(errText(x));
                    }
                  }}
                >
                  remove
                </button>
              </li>
            ))}
          </ul>
        )}
      </Async>
      {supported ? (
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              const begin = await run(() => post<{ options: CreationOptions; key: string }>("/passkeys/register/begin", {}));
              const body = await createPasskey(begin.options);
              await post(`/passkeys/register/finish?key=${encodeURIComponent(begin.key)}&label=${encodeURIComponent(label)}`, body);
              setLabel("");
              toast("passkey added");
              bump();
            } catch (x) {
              setErr(errText(x) || "that passkey was not added.");
            }
          }}
        >
          <label className="field">
            a name for this one
            <input value={label} onChange={(e) => setLabel(e.target.value)} placeholder="phone, laptop, security key" maxLength={60} />
          </label>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <button className="button button-primary">add a passkey</button>
        </form>
      ) : (
        <p className="muted">this browser can not make passkeys.</p>
      )}
    </Card>
  );
}

function Sessions() {
  const res = useResource<{ items: Session[] }>("/sessions");
  const history = useResource<{ items: Login[] }>("/security/login-history?limit=20");
  const run = useStepUp();
  const [confirm, setConfirm] = useState(false);
  return (
    <>
      <Card title="signed in on">
        <Async res={res}>
          {(d) => (
            <ul className="list">
              {d.items.map((s) => (
                <li key={s.id} className="row">
                  <div className="grow">
                    <b>{s.current ? "this device" : s.user_agent || "a device"}</b>
                    <div className="muted">
                      last seen {when(s.last_seen_at)} · signed in {when(s.created_at)}
                    </div>
                  </div>
                  {!s.current && (
                    <button
                      className="button"
                      onClick={async () => {
                        await del(`/sessions/${s.id}`);
                        bump();
                      }}
                    >
                      sign out
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </Async>
        {!confirm ? (
          <button className="button" onClick={() => setConfirm(true)}>
            panic lock
          </button>
        ) : (
          <div className="stack">
            <p>this signs out every device and revokes every token, right now. you will sign in again with your password.</p>
            <div className="row">
              <button
                className="button button-primary"
                onClick={async () => {
                  await run(() => post("/security/panic-lock", { confirm: true }));
                  window.location.reload();
                }}
              >
                lock everything
              </button>
              <button className="button" onClick={() => setConfirm(false)}>
                not now
              </button>
            </div>
          </div>
        )}
      </Card>
      <Card title="recent sign-ins">
        <Async res={history} empty={(d) => d.items.length === 0 && "nothing yet"}>
          {(d) => (
            <ul className="list">
              {d.items.map((l, i) => (
                <li key={i} className="row">
                  <span className="grow">
                    {when(l.at)} · {l.kind}
                  </span>
                  {l.new_device && <Status kind="warn">new device</Status>}
                  {l.kind === "failed" && <Status kind="bad">failed</Status>}
                </li>
              ))}
            </ul>
          )}
        </Async>
      </Card>
    </>
  );
}

function AuditLog() {
  const res = useResource<{ items: Audit[] }>("/audit");
  return (
    <Card title="what changed in your settings">
      <p className="muted">tokens, webhooks, passkeys, backups and similar. it can be added to and never edited.</p>
      <Async res={res} empty={(d) => d.items.length === 0 && "nothing yet"}>
        {(d) => (
          <ul className="list">
            {d.items.slice(0, 40).map((a) => (
              <li key={a.id}>
                {when(a.at)} · {a.action.replace(/_/g, " ")}
              </li>
            ))}
          </ul>
        )}
      </Async>
    </Card>
  );
}

export default function Access() {
  return (
    <Page title="access and security">
      <Tokens />
      <Webhooks />
      <Passkeys />
      <SingleSignOn />
      <Assistant />
      <Sessions />
      <AuditLog />
    </Page>
  );
}
