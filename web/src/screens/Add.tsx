import { useState } from "react";
import { useResource } from "../data/useResource";
import { post } from "../data/client";
import { bump } from "../data/sync";
import { Card, Page, useToast } from "../app/ui";
import { toCents } from "./Money";
import { navigate } from "../app/router";

type Account = { id: string; name: string; display_name: string };

/** Quick add: a cash purchase, or whatever was shared to sofar (a receipt photo's text, a note). */
export default function Add({ shared }: { shared?: string }) {
  const accts = useResource<{ items: Account[] }>("/accounts");
  const toast = useToast();
  const [amount, setAmount] = useState("");
  const [desc, setDesc] = useState(shared ?? "");
  const [date, setDate] = useState(() => new Date().toISOString().slice(0, 10));
  const [account, setAccount] = useState("");
  const [income, setIncome] = useState(false);
  const [err, setErr] = useState("");
  const list = accts.data?.items ?? [];
  const chosen = account || list[0]?.id || "";
  const cents = toCents(amount);
  return (
    <Page title="add a transaction">
      <Card>
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setErr("");
            try {
              await post("/transactions", { account_id: chosen, date, amount: income ? cents : -cents, description: desc });
              toast("added. it is waiting in review.");
              bump();
              navigate("review");
            } catch (x) {
              setErr((x as Error).message);
            }
          }}
        >
          {shared && <p className="muted">shared with sofar. check the amount and save.</p>}
          <label className="field">
            what
            <input type="text" value={desc} onChange={(e) => setDesc(e.target.value)} />
          </label>
          <label className="field">
            how much
            <input type="text" inputMode="decimal" value={amount} placeholder="0.00" onChange={(e) => setAmount(e.target.value)} />
          </label>
          <label className="check">
            <input type="checkbox" checked={income} onChange={(e) => setIncome(e.target.checked)} /> money in
          </label>
          <label className="field">
            when
            <input type="date" value={date} onChange={(e) => setDate(e.target.value)} />
          </label>
          <label className="field">
            account
            <select value={chosen} onChange={(e) => setAccount(e.target.value)}>
              {list.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.display_name || a.name}
                </option>
              ))}
            </select>
          </label>
          {err && (
            <p className="state state-error" role="alert">
              {err}
            </p>
          )}
          <button className="button button-primary" disabled={!desc || cents <= 0 || !chosen}>
            save
          </button>
        </form>
      </Card>
    </Page>
  );
}
