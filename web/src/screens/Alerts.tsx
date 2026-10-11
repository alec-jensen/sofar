import { useEffect, useState } from "react";
import { ApiError, del, post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { Async, Card, Page, Status, useToast } from "../app/ui";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error ? e.message : "that did not work.");
const hourLabel = (h: number) => `${((h + 11) % 12) + 1}${h < 12 ? "am" : "pm"}`;

type InboxItem = { id: number; alert_id: string; title: string; body: string; severity: number; created_at: string; read: boolean; held: boolean };
type AlertDef = { id: string; name: string; group: string; severity: number; unit: string; managed: boolean; enabled: boolean; threshold: number; channels: string[]; digest: boolean };
type Channel = { name: string; kind: string; options: Record<string, string>; secrets_set: string[] | Record<string, boolean> };

// which settings each kind of channel takes; secrets show as dots and are sealed on the server
const FIELDS: Record<string, { key: string; label: string; secret?: boolean }[]> = {
  ntfy: [{ key: "url", label: "server address" }, { key: "topic", label: "topic" }, { key: "token", label: "access token", secret: true }],
  gotify: [{ key: "url", label: "server address" }, { key: "token", label: "app token", secret: true }],
  pushover: [{ key: "app_token", label: "app token", secret: true }, { key: "user_key", label: "user key", secret: true }],
  telegram: [{ key: "token", label: "bot token", secret: true }, { key: "chat_id", label: "chat id" }],
  matrix: [{ key: "url", label: "homeserver address" }, { key: "token", label: "access token", secret: true }, { key: "room", label: "room id" }],
  discord: [{ key: "webhook_url", label: "webhook address", secret: true }],
  webhook: [{ key: "url", label: "address" }, { key: "secret", label: "signing secret", secret: true }],
  email: [{ key: "addr", label: "mail server and port" }, { key: "from", label: "from" }, { key: "to", label: "to" }, { key: "username", label: "user" }, { key: "password", label: "password", secret: true }],
};

function Inbox() {
  const res = useResource<{ items: InboxItem[]; unread: number }>("/inbox");
  return (
    <Card title="your alerts">
      <Async res={res} empty={(d) => d.items.length === 0 && "nothing needs you"}>
        {(d) => (
          <ul className="list stack-list">
            {d.items.map((x) => (
              <li key={x.id}>
                <div className="row">
                  <b className="grow">{x.title}</b>
                  {!x.read && <Status kind={x.severity >= 2 ? "bad" : "warn"}>new</Status>}
                </div>
                <span>{x.body}</span>
                <div className="row">
                  <span className="muted">{new Date(x.created_at).toLocaleString()}</span>
                  <span className="row">
                    {!x.read && (
                      <button
                        className="button"
                        onClick={async () => {
                          await post(`/inbox/${x.id}/read`, {});
                          bump();
                        }}
                      >
                        got it
                      </button>
                    )}
                    <button
                      className="button"
                      onClick={async () => {
                        await post(`/inbox/${x.id}/snooze`, { days: 3 });
                        bump();
                      }}
                    >
                      remind me in 3 days
                    </button>
                    <button
                      className="button"
                      onClick={async () => {
                        await post(`/inbox/${x.id}/dismiss`, {});
                        bump();
                      }}
                    >
                      dismiss
                    </button>
                  </span>
                </div>
              </li>
            ))}
          </ul>
        )}
      </Async>
    </Card>
  );
}

function Rows({ a, channels }: { a: AlertDef; channels: string[] }) {
  const [s, setS] = useState(a);
  const toast = useToast();
  useEffect(() => setS(a), [a]);
  const save = async (n: AlertDef) => {
    setS(n);
    await put(`/alerts/${n.id}`, { enabled: n.enabled, threshold: n.threshold, channels: n.channels, digest: n.digest });
    toast("saved");
    bump();
  };
  return (
    <li>
      <div className="row">
        <label className="check grow">
          <input type="checkbox" checked={s.enabled} onChange={(e) => save({ ...s, enabled: e.target.checked })} /> {s.name}
        </label>
      </div>
      {s.enabled && (
        <div className="row">
          {s.unit && !s.managed && (
            <label className="field grow">
              tell me at ({s.unit})
              <input inputMode="numeric" defaultValue={s.threshold} onBlur={(e) => Number(e.target.value) !== s.threshold && save({ ...s, threshold: Number(e.target.value) || 0 })} />
            </label>
          )}
          {channels.length > 0 && (
            <fieldset className="row">
              <legend className="muted">also send to</legend>
              {channels.map((c) => (
                <label key={c} className="check">
                  <input type="checkbox" checked={s.channels.includes(c)} onChange={(e) => save({ ...s, channels: e.target.checked ? [...s.channels, c] : s.channels.filter((x) => x !== c) })} /> {c}
                </label>
              ))}
            </fieldset>
          )}
        </div>
      )}
    </li>
  );
}

function Settings() {
  const res = useResource<{ alerts: AlertDef[]; quiet_hours: { from: number; to: number } }>("/alerts");
  const ch = useResource<{ channels: Channel[] }>("/alert-channels");
  const names = ch.data?.channels.map((c) => c.name) ?? [];
  const hours = Array.from({ length: 24 }, (_, h) => h);
  return (
    <Card title="what to tell you about">
      <p className="muted">every alert is a nudge. none of them changes your plan or stops you doing anything.</p>
      <Async res={res}>
        {(d) => {
          const groups = [...new Set(d.alerts.map((a) => a.group))];
          return (
            <div className="stack">
              <div className="row">
                <label className="field grow">
                  quiet from
                  <select
                    value={d.quiet_hours.from}
                    onChange={async (e) => {
                      await put("/alerts/quiet-hours", { ...d.quiet_hours, from: Number(e.target.value) });
                      bump();
                    }}
                  >
                    {hours.map((h) => (
                      <option key={h} value={h}>
                        {hourLabel(h)}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="field grow">
                  until
                  <select
                    value={d.quiet_hours.to}
                    onChange={async (e) => {
                      await put("/alerts/quiet-hours", { ...d.quiet_hours, to: Number(e.target.value) });
                      bump();
                    }}
                  >
                    {hours.map((h) => (
                      <option key={h} value={h}>
                        {hourLabel(h)}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              {groups.map((g) => (
                <section key={g} aria-label={g}>
                  <h3>{g}</h3>
                  <ul className="list stack-list">
                    {d.alerts
                      .filter((a) => a.group === g)
                      .map((a) => (
                        <Rows key={a.id} a={a} channels={names} />
                      ))}
                  </ul>
                </section>
              ))}
            </div>
          );
        }}
      </Async>
    </Card>
  );
}

function Channels() {
  const res = useResource<{ channels: Channel[]; kinds: string[] }>("/alert-channels");
  const toast = useToast();
  const [kind, setKind] = useState("ntfy");
  const [name, setName] = useState("");
  const [opts, setOpts] = useState<Record<string, string>>({});
  const [priv, setPriv] = useState(false);
  const [err, setErr] = useState("");
  const fields = FIELDS[kind] ?? [];
  return (
    <Card title="where alerts go">
      <p className="muted">besides this app, an alert can go to a service you run or use. only a short title and body are sent, with no account numbers.</p>
      <Async res={res} empty={(d) => d.channels.length === 0 && "only this app so far"}>
        {(d) => (
          <ul className="list">
            {d.channels.map((c) => (
              <li key={c.name}>
                <span className="grow">
                  {c.name} <span className="muted">{c.kind}</span>
                </span>
                <button
                  className="button"
                  onClick={async () => {
                    try {
                      await post(`/alert-channels/${c.name}/test`, {});
                      toast("test sent");
                    } catch (x) {
                      toast(errText(x));
                    }
                  }}
                >
                  send a test
                </button>
                <button
                  className="button"
                  onClick={async () => {
                    await del(`/alert-channels/${c.name}`);
                    bump();
                  }}
                >
                  remove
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
            await put(`/alert-channels/${encodeURIComponent(name)}`, { kind, options: { ...opts, ...(priv ? { allow_private: "true" } : {}) } });
            setName("");
            setOpts({});
            toast("saved");
            bump();
          } catch (x) {
            setErr(errText(x));
          }
        }}
      >
        <h3>add or replace one</h3>
        <div className="row">
          <label className="field grow">
            name
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="phone" />
          </label>
          <label className="field grow">
            kind
            <select
              value={kind}
              onChange={(e) => {
                setKind(e.target.value);
                setOpts({});
              }}
            >
              {(res.data?.kinds ?? Object.keys(FIELDS)).map((k) => (
                <option key={k} value={k}>
                  {k}
                </option>
              ))}
            </select>
          </label>
        </div>
        {fields.map((f) => (
          <label className="field" key={f.key}>
            {f.label}
            <input type={f.secret ? "password" : "text"} autoComplete="off" value={opts[f.key] ?? ""} onChange={(e) => setOpts({ ...opts, [f.key]: e.target.value })} />
          </label>
        ))}
        <label className="check">
          <input type="checkbox" checked={priv} onChange={(e) => setPriv(e.target.checked)} /> it is on my own network (allow a private address)
        </label>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
        <button className="button" disabled={!name.trim()}>
          save channel
        </button>
      </form>
    </Card>
  );
}

export default function Alerts() {
  return (
    <Page title="alerts">
      <Inbox />
      <Settings />
      <Channels />
    </Page>
  );
}
