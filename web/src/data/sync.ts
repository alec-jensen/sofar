// The outbox and the sync loop. A review decision is applied optimistically by
// the screen, sent with an idempotency key, and queued if the network is gone.
// On reconnect the outbox is pushed first, then everything is pulled again.
import { ApiError, request } from "./client";
import { outboxAdd, outboxList, outboxRemove, type Intent } from "./cache";

export type SubmitResult = { queued: false; response: unknown } | { queued: true };

type Listener = () => void;
const listeners = new Set<Listener>();
let version = 0;

/** Subscribe to "something changed on the server or in the outbox". */
export function onChange(fn: Listener): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}
export function bump() {
  version++;
  listeners.forEach((l) => l());
}
export const changeVersion = () => version;

export type Rejection = { intent: Intent; message: string };
const rejected: Rejection[] = [];
export const takeRejections = () => rejected.splice(0, rejected.length);

/**
 * Send an intent now. If the server cannot be reached it is kept in the outbox
 * and sent later with the same key. Anything the server refuses (4xx) is
 * reported, never retried.
 */
export async function submit(i: Omit<Intent, "at">): Promise<SubmitResult> {
  const intent: Intent = { ...i, at: Date.now() };
  try {
    const response = await request(intent.method, intent.path, intent.body, intent.key);
    bump();
    return { queued: false, response };
  } catch (e) {
    if (e instanceof ApiError && e.offline) {
      await outboxAdd(intent);
      bump();
      return { queued: true };
    }
    throw e;
  }
}

let flushing: Promise<number> | null = null;

/** Push the outbox in order. Stops at the first network failure; returns how many were delivered. */
export function flush(): Promise<number> {
  flushing ??= (async () => {
    let sent = 0;
    try {
      for (const i of await outboxList()) {
        try {
          await request(i.method, i.path, i.body, i.key);
          await outboxRemove(i.key);
          sent++;
        } catch (e) {
          if (e instanceof ApiError && e.offline) break;
          // the server looked at it and said no: do not retry, tell the screen
          await outboxRemove(i.key);
          rejected.push({ intent: i, message: e instanceof Error ? e.message : "that change was not accepted" });
        }
      }
    } finally {
      flushing = null;
    }
    if (sent) bump();
    return sent;
  })();
  return flushing;
}

export async function pending(): Promise<Intent[]> {
  return outboxList();
}

/** True when a transaction has a decision still waiting in the outbox. */
export async function hasPending(txn: string): Promise<boolean> {
  return (await outboxList()).some((i) => i.txn === txn);
}

type ChangesResponse = { cursor: number; full_resync: boolean; review_count: number };
let cursor = 0;

/** Pull what changed since the last cursor and tell the screens to refetch. */
export async function pull(): Promise<ChangesResponse | null> {
  try {
    const c = await request<ChangesResponse>("GET", `/sync/changes?cursor=${cursor}`);
    const changed = c.cursor !== cursor;
    cursor = c.cursor;
    if (changed) bump();
    return c;
  } catch {
    return null;
  }
}

/** Reconnect: outbox first, then pull. */
export async function reconnect() {
  await flush();
  await pull();
}

/**
 * Keep in step with the server: flush on reconnect and listen to the event
 * stream (falling back to a slow poll). Returns a stop function.
 */
export function startSync(opts: { poll?: number } = {}): () => void {
  const online = () => void reconnect();
  window.addEventListener("online", online);
  let es: EventSource | null = null;
  let timer: ReturnType<typeof setInterval> | undefined;
  if (typeof EventSource !== "undefined") {
    es = new EventSource("/api/v1/stream");
    es.addEventListener("changed", () => void pull());
    es.onerror = () => {
      // the browser reconnects by itself; meanwhile try the outbox when we are back
      void flush();
    };
  } else {
    timer = setInterval(() => void pull(), opts.poll ?? 30000);
  }
  void reconnect();
  return () => {
    window.removeEventListener("online", online);
    es?.close();
    if (timer) clearInterval(timer);
  };
}
