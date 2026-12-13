// Typed client for /api/v1. Errors use { error: { code, message } } (api/openapi.yaml).
// Reads go through the cache (see cache.ts); writes that are review decisions go
// through the outbox (outbox.ts). No budget math lives here (ADR-0003).
import type { paths } from "./schema";

export type Paths = paths;

export class ApiError extends Error {
  constructor(
    message: string,
    public status: number,
    public code: string,
  ) {
    super(message);
  }
  /** True when the request never reached the server. */
  get offline() {
    return this.status === 0;
  }
}

export type Method = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export function newKey(): string {
  return (globalThis.crypto?.randomUUID?.() ?? `k-${Date.now()}-${Math.random().toString(36).slice(2)}`) as string;
}

export async function request<T = unknown>(method: Method, path: string, body?: unknown, key?: string): Promise<T> {
  const headers: Record<string, string> = {};
  // the server wants JSON on every write, including a delete that carries no body
  if (method !== "GET" || body !== undefined) headers["Content-Type"] = "application/json";
  if (key) headers["Idempotency-Key"] = key;
  let r: Response;
  try {
    r = await fetch("/api/v1" + path, {
      method,
      credentials: "same-origin",
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError("sofar can not be reached right now.", 0, "network");
  }
  if (!r.ok) {
    const data = await r.json().catch(() => null);
    const e = data?.error;
    throw new ApiError(
      typeof e?.message === "string" ? e.message : "something went wrong.",
      r.status,
      typeof e?.code === "string" ? e.code : "unknown",
    );
  }
  if (r.status === 204) return undefined as T;
  return r.json() as Promise<T>;
}

export const get = <T>(path: string) => request<T>("GET", path);
/** A write the user can safely repeat: the key makes a retry a no-op on the server. */
export const post = <T>(path: string, body: unknown = {}, key = newKey()) => request<T>("POST", path, body, key);
export const put = <T>(path: string, body: unknown, key = newKey()) => request<T>("PUT", path, body, key);
export const patch = <T>(path: string, body: unknown, key = newKey()) => request<T>("PATCH", path, body, key);
export const del = <T>(path: string, key = newKey()) => request<T>("DELETE", path, undefined, key);

// ---- shapes the screens use (kept small; the full set is in schema.d.ts) ----

export type Txn = {
  id: string;
  memo?: string;
  account_id: string;
  date: string;
  amount: number;
  description: string;
  payee: string;
  pending: boolean;
  category_id: string | null;
  bucket: string | null;
  note: string;
  hidden: boolean;
  reviewed: boolean;
  month: string;
  tags: string[];
};

export type Suggestion = {
  category: string;
  source: string;
  confidence: number;
  reason: string;
  rule_id: string | null;
  alternatives: { category: string; confidence: number; source: string }[];
  flags: string[];
};

export type QueueItem = { transaction: Txn; suggestion: Suggestion | null; group_key: string; audit: boolean };

export type Home = {
  month: string;
  spend_left: number;
  per_day: number;
  last_day_extra: number;
  learning: boolean;
  partial: boolean;
  overcommitted: number;
  uncategorized: number;
  stale: boolean;
  data_as_of: string | null;
  unreviewed_count: number;
  has_data: boolean;
  held_deposits: number;
  plan_so_far: number;
  plan_expected: number;
  /** pending money going out (never in the plan) and the number left once it posts; absent on older servers */
  pending_out?: number;
  safe_after_pending?: number;
  cash_check?: { amber: boolean; free: number } | null;
};

export type CategoryGroup = { id: string; name: string; bucket: string; categories: { id: string; name: string }[] };
