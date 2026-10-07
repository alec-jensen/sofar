import { useCallback, useEffect, useRef, useState } from "react";
import { newKey } from "../data/client";
import { submit } from "../data/sync";

export type Decision = { txn: string; label: string; path: string; body: Record<string, unknown> };

/**
 * Review decisions are applied optimistically (the card leaves at once) and
 * held for a few seconds so an undo toast can really undo them; then they go
 * through the outbox with an idempotency key, so an offline decision is sent
 * on reconnect. Nothing here changes a budget number: those only change when
 * the server sends a new snapshot.
 */
export function useDecisions(hold = 4000) {
  const [decided, setDecided] = useState<Set<string>>(new Set());
  const held = useRef(new Map<string, { timer: ReturnType<typeof setTimeout>; d: Decision; key: string }>());
  const [error, setError] = useState("");

  const send = useCallback(async (d: Decision, key: string) => {
    try {
      await submit({ key, method: "POST", path: d.path, body: d.body, label: d.label, txn: d.txn });
    } catch (e) {
      // the server looked at it and refused: bring the card back with the reason
      setError(e instanceof Error ? e.message : "that change was not accepted");
      setDecided((s) => {
        const n = new Set(s);
        n.delete(d.txn);
        return n;
      });
    }
  }, []);

  const commit = useCallback(
    (txn: string) => {
      const h = held.current.get(txn);
      if (!h) return;
      clearTimeout(h.timer);
      held.current.delete(txn);
      void send(h.d, h.key);
    },
    [send],
  );

  const decide = useCallback(
    (d: Decision) => {
      setError("");
      setDecided((s) => new Set(s).add(d.txn));
      const key = newKey();
      held.current.set(d.txn, { d, key, timer: setTimeout(() => commit(d.txn), hold) });
    },
    [commit, hold],
  );

  const undo = useCallback((txn: string) => {
    const h = held.current.get(txn);
    if (h) {
      clearTimeout(h.timer);
      held.current.delete(txn);
    }
    setDecided((s) => {
      const n = new Set(s);
      n.delete(txn);
      return n;
    });
  }, []);

  const commitAll = useCallback(() => [...held.current.keys()].forEach(commit), [commit]);
  useEffect(() => {
    const vis = () => document.visibilityState === "hidden" && commitAll();
    document.addEventListener("visibilitychange", vis);
    window.addEventListener("pagehide", commitAll);
    return () => {
      document.removeEventListener("visibilitychange", vis);
      window.removeEventListener("pagehide", commitAll);
      commitAll(); // leaving the screen sends what is waiting
    };
  }, [commitAll]);

  return { decided, decide, undo, commitAll, error, clearError: () => setError("") };
}
