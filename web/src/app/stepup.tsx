import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from "react";
import { ApiError, post } from "../data/client";
import { Sheet } from "./ui";

type Run = <T>(fn: () => Promise<T>) => Promise<T>;
const StepUpContext = createContext<Run>((fn) => fn());

/**
 * Some things (exports, backups, tokens, deleting everything) want the password again within the last five minutes.
 * `run` tries the action; if the server asks for confirmation it shows the password sheet, confirms, and tries once more.
 */
export const useStepUp = () => useContext(StepUpContext);

export function StepUpProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const waiting = useRef<{ ok: () => void; no: (e: Error) => void } | null>(null);

  const ask = useCallback(
    () =>
      new Promise<void>((ok, no) => {
        waiting.current = { ok, no };
        setPassword("");
        setError("");
        setOpen(true);
      }),
    [],
  );

  const run = useCallback<Run>(
    async (fn) => {
      try {
        return await fn();
      } catch (e) {
        if (!(e instanceof ApiError) || e.code !== "step_up_required") throw e;
      }
      await ask();
      return fn();
    },
    [ask],
  );

  const close = () => {
    setOpen(false);
    waiting.current?.no(new Error("cancelled"));
    waiting.current = null;
  };

  return (
    <StepUpContext.Provider value={run}>
      {children}
      <Sheet title="confirm it is you" open={open} onClose={close}>
        <form
          className="stack"
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            setError("");
            try {
              await post("/security/step-up", { password });
              setOpen(false);
              waiting.current?.ok();
              waiting.current = null;
            } catch (err) {
              setError(err instanceof Error ? err.message : "that did not work.");
            } finally {
              setBusy(false);
            }
          }}
        >
          <p className="muted">this needs your password again. it stays confirmed for five minutes.</p>
          <label className="field">
            password
            <input type="password" autoComplete="current-password" autoFocus value={password} onChange={(e) => setPassword(e.target.value)} />
          </label>
          {error && (
            <p className="state state-error" role="alert">
              {error}
            </p>
          )}
          <button className="button button-primary" disabled={busy || !password}>
            confirm
          </button>
        </form>
      </Sheet>
    </StepUpContext.Provider>
  );
}
