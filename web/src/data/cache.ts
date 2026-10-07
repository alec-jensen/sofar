// IndexedDB cache and outbox. The app opens from the cache and labels data with
// its age; numbers are only ever replaced by what the server sends (ADR-0003).
// Browser storage can be missing or blocked: everything here degrades to memory.
import { openDB, type IDBPDatabase } from "idb";

export type Cached<T> = { value: T; at: number };

const DB_NAME = "sofar-v2";

let dbp: Promise<IDBPDatabase | null> | null = null;
function db(): Promise<IDBPDatabase | null> {
  dbp ??= Promise.race([
    openDB(DB_NAME, 1, {
      upgrade(d) {
        d.createObjectStore("cache");
        d.createObjectStore("outbox", { keyPath: "key" });
      },
    }),
    new Promise<null>((resolve) => setTimeout(() => resolve(null), 4000)),
  ]).catch(() => null);
  return dbp;
}

/** Test hook: forget everything held, in memory and in the database. */
export async function resetCacheForTests() {
  memory.clear();
  memoryOutbox.length = 0;
  const d = await db();
  await d?.clear("cache").catch(() => {});
  await d?.clear("outbox").catch(() => {});
}

const memory = new Map<string, Cached<unknown>>();

export async function cacheGet<T>(key: string): Promise<Cached<T> | undefined> {
  const hit = memory.get(key) as Cached<T> | undefined;
  if (hit) return hit;
  const d = await db();
  const v = (await d?.get("cache", key).catch(() => undefined)) as Cached<T> | undefined;
  if (v) memory.set(key, v);
  return v;
}

export async function cacheSet<T>(key: string, value: T): Promise<Cached<T>> {
  const entry: Cached<T> = { value, at: Date.now() };
  memory.set(key, entry);
  const d = await db();
  await d?.put("cache", entry, key).catch(() => {});
  return entry;
}

export async function cacheClear() {
  memory.clear();
  const d = await db();
  await d?.clear("cache").catch(() => {});
}

// ---- outbox: intents waiting to reach the server, each with an idempotency key ----

export type Intent = {
  key: string; // idempotency key, also the outbox id
  method: "POST" | "PATCH" | "PUT" | "DELETE";
  path: string;
  body?: unknown;
  at: number;
  /** What the optimistic update showed, so a rejected intent can be explained. */
  label: string;
  /** The transaction this intent decides, so later sync updates do not undo it. */
  txn?: string;
};

const memoryOutbox: Intent[] = [];

export async function outboxAdd(i: Intent) {
  memoryOutbox.push(i);
  const d = await db();
  await d?.put("outbox", i).catch(() => {});
}

export async function outboxList(): Promise<Intent[]> {
  const d = await db();
  const stored = ((await d?.getAll("outbox").catch(() => [])) ?? []) as Intent[];
  const byKey = new Map<string, Intent>();
  for (const i of [...stored, ...memoryOutbox]) byKey.set(i.key, i);
  return [...byKey.values()].sort((a, b) => a.at - b.at);
}

export async function outboxRemove(key: string) {
  const idx = memoryOutbox.findIndex((i) => i.key === key);
  if (idx >= 0) memoryOutbox.splice(idx, 1);
  const d = await db();
  await d?.delete("outbox", key).catch(() => {});
}
