import { useState } from "react";
import { ApiError, del, post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { useStepUp } from "../app/stepup";
import { Async, Card, Status, useToast } from "../app/ui";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error && e.message !== "cancelled" ? e.message : "");

type AssistantSettings = { enabled: boolean; provider: string; endpoint: string; model: string; api_key_set: boolean; scope: string; redact: boolean; tools: Record<string, boolean>; external_suggester: boolean; allow_private: boolean };
type AssistantView = { settings: AssistantSettings; tools: { name: string; description: string; detail: boolean; write: boolean }[] };

export function Assistant() {
  const res = useResource<AssistantView>("/assistant-settings");
  const run = useStepUp();
  const toast = useToast();
  const [f, setF] = useState<(AssistantSettings & { api_key: string }) | null>(null);
  const [err, setErr] = useState("");
  const [q, setQ] = useState("");
  const [answer, setAnswer] = useState<{ text: string; citations: string[] } | null>(null);
  const [asking, setAsking] = useState(false);
  const cur = f ?? (res.data ? { ...res.data.settings, api_key: "" } : null);
  return (
    <Card title="assistant">
      <p className="muted">off unless you turn it on. it uses a model you choose, sees totals and not your transactions unless you widen that, and every question and answer is logged.</p>
      <Async res={res}>
        {(d) =>
          cur && (
            <form
              className="stack"
              onSubmit={async (e) => {
                e.preventDefault();
                setErr("");
                try {
                  await run(() => put("/assistant-settings", cur));
                  setF(null);
                  toast("saved");
                  bump();
                } catch (x) {
                  setErr(errText(x));
                }
              }}
            >
              <label className="check">
                <input type="checkbox" checked={cur.enabled} onChange={(e) => setF({ ...cur, enabled: e.target.checked })} /> use an assistant
              </label>
              <div className="row">
                <label className="field grow">
                  model service
                  <select value={cur.provider} onChange={(e) => setF({ ...cur, provider: e.target.value })}>
                    <option value="none">none</option>
                    <option value="openai">openai or any compatible one</option>
                    <option value="anthropic">anthropic</option>
                  </select>
                </label>
                <label className="field grow">
                  model
                  <input value={cur.model} onChange={(e) => setF({ ...cur, model: e.target.value })} />
                </label>
              </div>
              <label className="field">
                address
                <input type="url" value={cur.endpoint} onChange={(e) => setF({ ...cur, endpoint: e.target.value })} placeholder="https://" />
              </label>
              <label className="field">
                key {cur.api_key_set && <span className="muted">(saved, leave empty to keep it)</span>}
                <input type="password" autoComplete="off" value={cur.api_key} onChange={(e) => setF({ ...cur, api_key: e.target.value })} />
              </label>
              <label className="check">
                <input type="checkbox" checked={cur.allow_private} onChange={(e) => setF({ ...cur, allow_private: e.target.checked })} /> it runs on my own network
              </label>
              <label className="field">
                what it may see
                <select value={cur.scope} onChange={(e) => setF({ ...cur, scope: e.target.value })}>
                  <option value="aggregates">totals and trends only</option>
                  <option value="transactions">individual transactions too</option>
                </select>
              </label>
              <label className="check">
                <input type="checkbox" checked={cur.redact} onChange={(e) => setF({ ...cur, redact: e.target.checked })} /> hide account numbers and names from it
              </label>
              <label className="check">
                <input type="checkbox" checked={cur.external_suggester} onChange={(e) => setF({ ...cur, external_suggester: e.target.checked })} /> ask it for category ideas (only the merchant name is sent)
              </label>
              <fieldset className="stack">
                <legend>what it may do</legend>
                {d.tools.map((t) => (
                  <label className="check" key={t.name}>
                    <input type="checkbox" checked={cur.tools?.[t.name] !== false} onChange={(e) => setF({ ...cur, tools: { ...cur.tools, [t.name]: e.target.checked } })} /> {t.description}
                    {t.detail && <span className="muted"> (needs the wider view)</span>}
                    {t.write && <span className="muted"> (changes things, asks first)</span>}
                  </label>
                ))}
              </fieldset>
              {err && (
                <p className="state state-error" role="alert">
                  {err}
                </p>
              )}
              <button className="button">save</button>
            </form>
          )
        }
      </Async>
      {res.data?.settings.enabled && (
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setAsking(true);
            setErr("");
            try {
              setAnswer(await post("/assistant/ask", { question: q }));
            } catch (x) {
              setErr(errText(x));
            } finally {
              setAsking(false);
            }
          }}
        >
          <label className="field">
            ask about your money
            <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="why is my number lower than last month?" />
          </label>
          <button className="button" disabled={asking || !q.trim()}>
            ask
          </button>
          {answer && (
            <div className="stack" aria-live="polite">
              <p>{answer.text}</p>
              {answer.citations?.length > 0 && <p className="muted">from: {answer.citations.join(", ")}</p>}
            </div>
          )}
        </form>
      )}
    </Card>
  );
}

type OIDC = { enabled: boolean; allow_private: boolean; issuer: string; client_id: string; client_secret_set: boolean; linked: boolean; linked_name: string };

export function SingleSignOn() {
  const res = useResource<OIDC>("/oidc");
  const run = useStepUp();
  const toast = useToast();
  const [f, setF] = useState<(OIDC & { client_secret: string }) | null>(null);
  const [err, setErr] = useState("");
  const cur = f ?? (res.data ? { ...res.data, client_secret: "" } : null);
  return (
    <Card title="single sign-on">
      <p className="muted">if you run your own identity provider, you can sign in through it. one identity can be linked, and only that one signs in.</p>
      <Async res={res}>
        {(d) =>
          cur && (
            <form
              className="stack"
              onSubmit={async (e) => {
                e.preventDefault();
                setErr("");
                try {
                  await run(() => put("/oidc", { enabled: cur.enabled, issuer: cur.issuer, client_id: cur.client_id, client_secret: cur.client_secret, allow_private: cur.allow_private }));
                  setF(null);
                  toast("saved");
                  bump();
                } catch (x) {
                  setErr(errText(x));
                }
              }}
            >
              <label className="check">
                <input type="checkbox" checked={cur.enabled} onChange={(e) => setF({ ...cur, enabled: e.target.checked })} /> allow sign-in through my provider
              </label>
              <label className="field">
                provider address
                <input type="url" value={cur.issuer} onChange={(e) => setF({ ...cur, issuer: e.target.value })} placeholder="https://" />
              </label>
              <label className="field">
                client id
                <input value={cur.client_id} onChange={(e) => setF({ ...cur, client_id: e.target.value })} />
              </label>
              <label className="field">
                client secret {d.client_secret_set && <span className="muted">(saved, leave empty to keep it)</span>}
                <input type="password" autoComplete="off" value={cur.client_secret} onChange={(e) => setF({ ...cur, client_secret: e.target.value })} />
              </label>
              <label className="check">
                <input type="checkbox" checked={cur.allow_private} onChange={(e) => setF({ ...cur, allow_private: e.target.checked })} /> it is on my own network
              </label>
              {err && (
                <p className="state state-error" role="alert">
                  {err}
                </p>
              )}
              <button className="button">save</button>
            </form>
          )
        }
      </Async>
      {res.data?.enabled && !res.data.linked && (
        <button
          className="button"
          onClick={async () => {
            try {
              const out = await run(() => post<{ url: string }>("/oidc/link", {}));
              window.location.assign(out.url);
            } catch (x) {
              setErr(errText(x));
            }
          }}
        >
          link my identity
        </button>
      )}
      {res.data?.linked && (
        <div className="row">
          <Status kind="ok">linked{res.data.linked_name ? ` as ${res.data.linked_name}` : ""}</Status>
          <button
            className="button"
            onClick={async () => {
              await run(() => del("/oidc/link"));
              bump();
            }}
          >
            unlink
          </button>
        </div>
      )}
    </Card>
  );
}
