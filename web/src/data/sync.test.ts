import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetCacheForTests, cacheGet, cacheSet, outboxList } from "./cache";
import { flush, hasPending, submit, takeRejections } from "./sync";
import { age } from "./useResource";

type Call = { method: string; path: string; key: string | null };
let calls: Call[];
let network: "up" | "down";
let refuse: Set<string>;

function fakeFetch(input: RequestInfo | URL, init?: RequestInit) {
  const path = String(input).replace("/api/v1", "");
  if (network === "down") return Promise.reject(new TypeError("offline"));
  const key = (init?.headers as Record<string, string> | undefined)?.["Idempotency-Key"] ?? null;
  calls.push({ method: init?.method ?? "GET", path, key });
  if (refuse.has(path)) return Promise.resolve(new Response(JSON.stringify({ error: { code: "invalid_input", message: "no such category" } }), { status: 400 }));
  return Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }));
}

beforeEach(async () => {
  await resetCacheForTests();
  calls = [];
  network = "up";
  refuse = new Set();
  vi.stubGlobal("fetch", vi.fn(fakeFetch));
});
afterEach(() => vi.unstubAllGlobals());

const intent = (n: number, path = `/review/t${n}/recategorize`) => ({ key: `k${n}`, method: "POST" as const, path, body: { category: "groceries" }, label: `item ${n}`, txn: `t${n}` });

describe("outbox", () => {
  it("sends at once when the network is up", async () => {
    const r = await submit(intent(1));
    expect(r.queued).toBe(false);
    expect(calls).toEqual([{ method: "POST", path: "/review/t1/recategorize", key: "k1" }]);
    expect(await outboxList()).toHaveLength(0);
  });

  it("queues offline, then delivers in order with the same keys on reconnect", async () => {
    network = "down";
    for (let i = 1; i <= 5; i++) expect((await submit(intent(i))).queued).toBe(true);
    expect((await outboxList()).map((i) => i.key)).toEqual(["k1", "k2", "k3", "k4", "k5"]);
    expect(await hasPending("t3")).toBe(true);
    expect(await flush()).toBe(0); // still down: nothing is lost
    expect(await outboxList()).toHaveLength(5);
    network = "up";
    expect(await flush()).toBe(5);
    expect(calls.map((c) => c.key)).toEqual(["k1", "k2", "k3", "k4", "k5"]);
    expect(await outboxList()).toHaveLength(0);
    expect(await hasPending("t3")).toBe(false);
  });

  it("does not retry what the server refused, and says so", async () => {
    network = "down";
    await submit(intent(1));
    await submit(intent(2));
    network = "up";
    refuse.add("/review/t1/recategorize");
    expect(await flush()).toBe(1);
    expect(await outboxList()).toHaveLength(0);
    const r = takeRejections();
    expect(r).toHaveLength(1);
    expect(r[0].intent.label).toBe("item 1");
    expect(r[0].message).toBe("no such category");
  });

  it("a refused request made while online is thrown to the caller", async () => {
    refuse.add("/review/t9/recategorize");
    await expect(submit(intent(9))).rejects.toThrow("no such category");
    expect(await outboxList()).toHaveLength(0);
  });
});

describe("cache", () => {
  it("keeps what it was given and when", async () => {
    await cacheSet("/home", { spend_left: 123 });
    const hit = await cacheGet<{ spend_left: number }>("/home");
    expect(hit?.value.spend_left).toBe(123);
    expect(Date.now() - (hit?.at ?? 0)).toBeLessThan(1000);
  });
  it("labels data with its age", () => {
    const now = 1_000_000_000;
    expect(age(now - 10_000, now)).toBe("just now");
    expect(age(now - 5 * 60_000, now)).toBe("5 minutes ago");
    expect(age(now - 3 * 3600_000, now)).toBe("3 hours ago");
    expect(age(now - 2 * 86400_000, now)).toBe("2 days ago");
    expect(age(undefined)).toBe("");
  });
});
