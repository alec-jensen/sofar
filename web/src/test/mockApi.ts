import { vi } from "vitest";

export type Route = unknown | ((init?: RequestInit) => unknown);
export type Calls = { method: string; path: string; body: unknown; key: string | null }[];

/** Stubs fetch with a route table keyed "METHOD /path". Unknown routes answer 404. */
export function mockApi(routes: Record<string, Route>) {
  const calls: Calls = [];
  const state = { offline: false };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (state.offline) throw new TypeError("offline");
      const url = String(input).replace("/api/v1", "");
      const path = url.split("?")[0];
      const method = init?.method ?? "GET";
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body: init?.body ? JSON.parse(String(init.body)) : undefined, key: headers["Idempotency-Key"] ?? null });
      const hit = routes[`${method} ${url}`] ?? routes[`${method} ${path}`];
      if (hit === undefined) return new Response(JSON.stringify({ error: { code: "not_found", message: "not found" } }), { status: 404 });
      const body = typeof hit === "function" ? (hit as (i?: RequestInit) => unknown)(init) : hit;
      if (body instanceof Response) return body;
      return new Response(JSON.stringify(body), { status: 200 });
    }),
  );
  return { calls, state };
}
