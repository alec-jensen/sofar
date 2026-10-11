import { useEffect, useState } from "react";
import { ApiError, post, put } from "../data/client";
import { useResource } from "../data/useResource";
import { bump } from "../data/sync";
import { useStepUp } from "../app/stepup";
import { Async, Card, Page, Status, useToast } from "../app/ui";

const errText = (e: unknown) => (e instanceof ApiError ? e.message : e instanceof Error && e.message !== "cancelled" ? e.message : "");

/** Asks for a file and saves what comes back. A file is not JSON, so this does not go through the shared client. */
async function download(method: "GET" | "POST", path: string, body: unknown, name: string) {
  const r = await fetch("/api/v1" + path, {
    method,
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: method === "POST" ? JSON.stringify(body ?? {}) : undefined,
  });
  if (!r.ok) {
    const d = await r.json().catch(() => null);
    throw new ApiError(d?.error?.message ?? "that did not work.", r.status, d?.error?.code ?? "unknown");
  }
  const blob = await r.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function Exports() {
  const run = useStepUp();
  const [format, setFormat] = useState("csv");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const [err, setErr] = useState("");
  return (
    <Card title="export your transactions">
      <form
        className="stack"
        onSubmit={async (e) => {
          e.preventDefault();
          setErr("");
          const q = new URLSearchParams({ format });
          if (from) q.set("from", from);
          if (to) q.set("to", to);
          try {
            await run(() => download("GET", "/export/transactions?" + q, undefined, `sofar-transactions.${format}`));
          } catch (x) {
            setErr(errText(x));
          }
        }}
      >
        <label className="field">
          format
          <select value={format} onChange={(e) => setFormat(e.target.value)}>
            <option value="csv">csv, for a spreadsheet</option>
            <option value="json">json, with accounts and categories</option>
            <option value="ofx">ofx, for other money software</option>
          </select>
        </label>
        <div className="row">
          <label className="field grow">
            from
            <input type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
          </label>
          <label className="field grow">
            to
            <input type="date" value={to} onChange={(e) => setTo(e.target.value)} />
          </label>
        </div>
        {err && (
          <p className="state state-error" role="alert">
            {err}
          </p>
        )}
        <button className="button">download</button>
      </form>
    </Card>
  );
}

type Schedule = {
  enabled: boolean;
  every: string;
  keep: number;
  passphrase_set: boolean;
  kind: string;
  path?: string;
  url?: string;
  username?: string;
  bucket?: string;
  region?: string;
  prefix?: string;
  allow_private: boolean;
  secret_set: boolean;
  last_run?: string;
  last_ok: boolean;
  last_note?: string;
};

function ScheduleCard() {
  const res = useResource<Schedule>("/backup/schedule");
  const run = useStepUp();
  const toast = useToast();
  const [f, setF] = useState({ enabled: false, every: "daily", keep: "7", passphrase: "", kind: "local", path: "", url: "", username: "", password: "", bucket: "", region: "", prefix: "", access_key: "", secret_key: "", allow_private: false });
  const [err, setErr] = useState("");
  useEffect(() => {
    const d = res.data;
    if (d) setF((x) => ({ ...x, enabled: d.enabled, every: d.every || "daily", keep: String(d.keep || 7), kind: d.kind || "local", path: d.path ?? "", url: d.url ?? "", username: d.username ?? "", bucket: d.bucket ?? "", region: d.region ?? "", prefix: d.prefix ?? "", allow_private: d.allow_private }));
  }, [res.data]);
  const set = (k: keyof typeof f, v: string | boolean) => setF({ ...f, [k]: v });
  return (
    <Card title="scheduled backup">
      <Async res={res}>
        {(d) => (
          <form
            className="stack"
            onSubmit={async (e) => {
              e.preventDefault();
              setErr("");
              try {
                await run(() =>
                  put("/backup/schedule", {
                    enabled: f.enabled,
                    every: f.every,
                    keep: Number(f.keep),
                    passphrase: f.passphrase,
                    target: { kind: f.kind, path: f.path, url: f.url, username: f.username, password: f.password, bucket: f.bucket, region: f.region, prefix: f.prefix, access_key: f.access_key, secret_key: f.secret_key, allow_private: f.allow_private },
                  }),
                );
                setF({ ...f, passphrase: "", password: "", secret_key: "" });
                toast("saved");
                bump();
              } catch (x) {
                setErr(errText(x));
              }
            }}
          >
            <p className="muted">an encrypted copy of everything you own, saved at 03:30. it is encrypted before it leaves this server, with a passphrase only you know.</p>
            <label className="check">
              <input type="checkbox" checked={f.enabled} onChange={(e) => set("enabled", e.target.checked)} /> make backups on a schedule
            </label>
            <div className="row">
              <label className="field grow">
                how often
                <select value={f.every} onChange={(e) => set("every", e.target.value)}>
                  <option value="daily">every night</option>
                  <option value="weekly">every sunday</option>
                </select>
              </label>
              <label className="field grow">
                keep the newest
                <input inputMode="numeric" value={f.keep} onChange={(e) => set("keep", e.target.value.replace(/\D/g, ""))} />
              </label>
            </div>
            <label className="field">
              passphrase {d.passphrase_set && <span className="muted">(saved, leave empty to keep it)</span>}
              <input type="password" autoComplete="new-password" value={f.passphrase} onChange={(e) => set("passphrase", e.target.value)} />
            </label>
            <label className="field">
              where to
              <select value={f.kind} onChange={(e) => set("kind", e.target.value)}>
                <option value="local">a folder on this server</option>
                <option value="webdav">a webdav share</option>
                <option value="s3">s3-compatible storage</option>
              </select>
            </label>
            {f.kind === "local" && (
              <label className="field">
                folder (a full path)
                <input value={f.path} onChange={(e) => set("path", e.target.value)} />
              </label>
            )}
            {f.kind !== "local" && (
              <label className="field">
                {f.kind === "webdav" ? "webdav address" : "storage endpoint"}
                <input type="url" value={f.url} onChange={(e) => set("url", e.target.value)} placeholder="https://" />
              </label>
            )}
            {f.kind === "webdav" && (
              <div className="row">
                <label className="field grow">
                  user
                  <input value={f.username} onChange={(e) => set("username", e.target.value)} />
                </label>
                <label className="field grow">
                  password {d.secret_set && <span className="muted">(saved)</span>}
                  <input type="password" autoComplete="off" value={f.password} onChange={(e) => set("password", e.target.value)} />
                </label>
              </div>
            )}
            {f.kind === "s3" && (
              <>
                <div className="row">
                  <label className="field grow">
                    bucket
                    <input value={f.bucket} onChange={(e) => set("bucket", e.target.value)} />
                  </label>
                  <label className="field grow">
                    region
                    <input value={f.region} onChange={(e) => set("region", e.target.value)} placeholder="us-east-1" />
                  </label>
                </div>
                <label className="field">
                  folder inside the bucket
                  <input value={f.prefix} onChange={(e) => set("prefix", e.target.value)} />
                </label>
                <div className="row">
                  <label className="field grow">
                    access key
                    <input value={f.access_key} onChange={(e) => set("access_key", e.target.value)} autoComplete="off" />
                  </label>
                  <label className="field grow">
                    secret key {d.secret_set && <span className="muted">(saved)</span>}
                    <input type="password" value={f.secret_key} onChange={(e) => set("secret_key", e.target.value)} autoComplete="off" />
                  </label>
                </div>
              </>
            )}
            {f.kind !== "local" && (
              <label className="check">
                <input type="checkbox" checked={f.allow_private} onChange={(e) => set("allow_private", e.target.checked)} /> it is on my own network (allow a private address)
              </label>
            )}
            {err && (
              <p className="state state-error" role="alert">
                {err}
              </p>
            )}
            {d.last_run && !d.last_run.startsWith("0001") && (
              <p>
                <Status kind={d.last_ok ? "ok" : "bad"}>{d.last_ok ? "last backup saved" : "last backup failed"}</Status> <span className="muted">{new Date(d.last_run).toLocaleString()} {d.last_note ? `· ${d.last_note}` : ""}</span>
              </p>
            )}
            <div className="row">
              <button className="button button-primary">save</button>
              <button
                type="button"
                className="button"
                disabled={!d.enabled}
                onClick={async () => {
                  try {
                    await post("/backup/run", {});
                    toast("backup saved");
                  } catch (x) {
                    toast(errText(x) || "the backup did not go through");
                  }
                  bump();
                }}
              >
                back up now
              </button>
            </div>
          </form>
        )}
      </Async>
    </Card>
  );
}

function ManualBackup() {
  const run = useStepUp();
  const toast = useToast();
  const [pass, setPass] = useState("");
  const [rpass, setRpass] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [err, setErr] = useState("");
  const [rerr, setRerr] = useState("");
  const [off, setOff] = useState<string[]>([]);
  return (
    <>
      <Card title="download a backup">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              await run(() => download("POST", "/backup/download", { passphrase: pass }, "sofar-backup.sofarbak"));
              setPass("");
            } catch (x) {
              setErr(errText(x));
            }
          }}
        >
          <p className="muted">one encrypted file with your transactions, decisions, rules, goals and settings. keep the passphrase somewhere other than this server: without it the file can not be opened.</p>
          <label className="field">
            passphrase (at least 8 characters)
            <input type="password" autoComplete="new-password" value={pass} onChange={(e) => setPass(e.target.value)} />
          </label>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <button className="button" disabled={pass.length < 8}>
            download backup
          </button>
        </form>
      </Card>
      <Card title="restore from a backup">
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            if (!file) return;
            setRerr("");
            try {
              const data = await new Promise<string>((ok, no) => {
                const r = new FileReader();
                r.onload = () => ok(String(r.result).split(",")[1] ?? "");
                r.onerror = () => no(new Error("that file could not be read."));
                r.readAsDataURL(file);
              });
              const out = await run(() => post<{ turned_off: string[] }>("/backup/restore", { passphrase: rpass, data }));
              setOff(out.turned_off ?? []);
              setRpass("");
              setFile(null);
              toast("restored");
              bump();
            } catch (x) {
              setRerr(errText(x));
            }
          }}
        >
          <p className="muted">this works only on an empty sofar. if there is anything here already, wipe it first.</p>
          <label className="field">
            backup file
            <input type="file" accept=".sofarbak" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          </label>
          <label className="field">
            passphrase
            <input type="password" autoComplete="off" value={rpass} onChange={(e) => setRpass(e.target.value)} />
          </label>
          {rerr && (
            <p className="state state-error" role="alert">
              {rerr}
            </p>
          )}
          {off.length > 0 && <p className="state">restored. these are switched off until you turn them back on: {off.join(", ")}.</p>}
          <button className="button" disabled={!file || !rpass}>
            restore
          </button>
        </form>
      </Card>
    </>
  );
}

function Wipe() {
  const run = useStepUp();
  const [open, setOpen] = useState(false);
  const [phrase, setPhrase] = useState("");
  const [err, setErr] = useState("");
  return (
    <Card title="delete everything" tone="warn">
      {!open ? (
        <>
          <p className="muted">removes your accounts, transactions, decisions, rules and goals. the starting categories stay. take a backup first.</p>
          <button className="button" onClick={() => setOpen(true)}>
            delete everything
          </button>
        </>
      ) : (
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              await run(() => post("/wipe", { confirm: phrase }));
              window.location.hash = "#/home";
              window.location.reload();
            } catch (x) {
              setErr(errText(x));
            }
          }}
        >
          <p>this can not be undone. to go on, type <b>wipe everything</b>.</p>
          <label className="field">
            type it here
            <input value={phrase} onChange={(e) => setPhrase(e.target.value)} autoComplete="off" />
          </label>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <div className="row">
            <button className="button button-primary" disabled={phrase.trim() !== "wipe everything"}>
              delete everything
            </button>
            <button type="button" className="button" onClick={() => setOpen(false)}>
              keep my data
            </button>
          </div>
        </form>
      )}
    </Card>
  );
}

export default function Data() {
  return (
    <Page title="your data">
      <Exports />
      <ManualBackup />
      <ScheduleCard />
      <Wipe />
    </Page>
  );
}
