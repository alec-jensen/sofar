// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetCacheForTests } from "../data/cache";
import { mockApi } from "../test/mockApi";
import { PrivacyProvider, ToastProvider } from "./ui";
import { StepUpProvider } from "./stepup";
import { Debts, NetWorth, Targets, Trips } from "../screens/Planning";
import Subs from "../screens/Subs";
import Recap from "../screens/Recap";
import Alerts from "../screens/Alerts";
import Reports from "../screens/Reports";
import Receipts from "../screens/Receipts";
import Import, { guess, headerOf } from "../screens/Import";

const wrap = (ui: React.ReactNode) =>
  render(
    <PrivacyProvider>
      <ToastProvider>
        <StepUpProvider>{ui}</StepUpProvider>
      </ToastProvider>
    </PrivacyProvider>,
  );

async function clean(container: HTMLElement) {
  const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
  expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
}

const groups = { groups: [{ id: "sp", name: "spending", bucket: "spending", categories: [{ id: "groceries", name: "groceries" }, { id: "dining_out", name: "dining out" }] }] };

beforeEach(async () => {
  await resetCacheForTests();
  location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("net worth, debts, trips, targets (S19.11, S19.13, S19.21, S19.23)", () => {
  it("net worth shows the server's total and flags a holdings disagreement", async () => {
    mockApi({
      "GET /net-worth": { home_currency: "USD", total: 1500000, assets: 2000000, liabilities: 500000, by_type: {}, lines: [{ id: "a", name: "brokerage", type: "investment", side: "asset", value: 2000000, native: 2000000, currency: "USD", as_of: null, manual: false, flag: "holdings do not match the balance" }, { id: "b", name: "card", type: "credit_card", side: "liability", value: 500000, native: 500000, currency: "USD", as_of: null, manual: false }] },
      "GET /net-worth/history": { points: [{ date: "2026-01-01", total: 1000000 }, { date: "2026-10-01", total: 1500000 }] },
    });
    const { container } = wrap(<NetWorth />);
    expect(await screen.findByText("$15,000")).toBeInTheDocument();
    expect(screen.getByText("holdings do not match the balance")).toBeInTheDocument();
    expect(await screen.findByText(/since 2026-01-01/)).toBeInTheDocument();
    await clean(container);
  });

  it("debts compare the two ways and say plainly when one never pays off", async () => {
    mockApi({
      "GET /debts": { items: [{ id: "d1", name: "card", apr_bp: 2400, minimum: 5000, balance: 300000, paid_off_on: null }] },
      "GET /debts/plan?extra=0": {
        goal_extra: 20000,
        plans: [
          { strategy: "avalanche", months: 0, total_interest: 0, total_paid: 0, payoffs: [], never_paid_off: ["card"] },
          { strategy: "snowball", months: 14, total_interest: 21000, total_paid: 321000, payoffs: [{ id: "d1", name: "card", month: { Y: 2027, M: 12 }, months: 14, interest: 21000 }], never_paid_off: [] },
        ],
      },
    });
    const { container } = wrap(<Debts />);
    expect(await screen.findByText(/card never gets paid off/)).toBeInTheDocument();
    expect(screen.getByText(/done in 14 months/)).toBeInTheDocument();
    expect(screen.getByText(/card by 2027-12/)).toBeInTheDocument();
    expect(screen.getByText(/your debt goal sets aside/)).toBeInTheDocument();
    await clean(container);
  });

  it("a trip opens to its report and tags what looks like part of it only when asked", async () => {
    const api = mockApi({
      "GET /trips": { items: [{ id: "t1", name: "lisbon", destination: "portugal", starts_on: "2026-09-01", ends_on: "2026-09-08", tag: "trip-lisbon", soft_target: null }] },
      "GET /trips/t1/report": { spent: 120000, per_day: 15000, days: 8, by_category: [{ key: "dining_out", label: "dining out", total: 60000 }], target_pct: null },
      "GET /trips/t1/candidates": { candidates: [{ id: "x1", date: "2026-09-02", description: "PASTEIS", amount: -450 }] },
      "POST /trips/t1/tag": { event_id: 5 },
    });
    const user = userEvent.setup();
    wrap(<Trips />);
    await user.click(await screen.findByRole("button", { name: "open" }));
    expect(await screen.findByText(/over 8 days/)).toBeInTheDocument();
    expect(api.calls.some((c) => c.method === "POST")).toBe(false);
    await user.click(await screen.findByRole("button", { name: "tag them all" }));
    await waitFor(() => expect(api.calls.find((c) => c.path === "/trips/t1/tag")?.body).toEqual({ ids: ["x1"] }));
  });

  it("a soft target says it is not a limit and shows progress", async () => {
    mockApi({
      "GET /soft-targets": { items: [{ id: "s1", scope: "category", ref: "dining_out", period: "monthly", amount: 20000, alert_pct: 90, name: "dining out", spent: 19000, pct: 95, alert: true, suggested: 18000 }] },
      "GET /categories": groups,
    });
    wrap(<Targets />);
    expect(await screen.findByText(/not a limit/)).toBeInTheDocument();
    expect(await screen.findByText("95% of the target")).toBeInTheDocument();
  });
});

describe("subscriptions, recap, alerts, reports (S19.3, S19.8, S19.9, S19.10)", () => {
  it("subscriptions show the yearly cost, a price rise and an overlap", async () => {
    mockApi({
      "GET /subscriptions/overview": {
        rows: [{ item_id: "i1", name: "streamer", kind: "subscription", amount: 1500, annual: 18000, monthly: 1500, next: "2026-11-01", increases: [{ date: "2026-08-01", amount: 1500 }], group: "video" }],
        monthly_total: 1500,
        annual_total: 18000,
        renewals: [{ date: "2026-11-01", name: "streamer", amount: 1500 }],
        duplicates: [{ group: "video", names: ["streamer", "other streamer"], why: "two video services" }],
      },
      "GET /trials": { items: [] },
      "GET /trials/detect": { candidates: [] },
      "GET /cancellations": { items: [{ id: "c1", name: "gym", cancelled_on: "2026-08-01", state: "charged", last_charge_on: "2026-09-01", last_charge_amount: 4000, note: "" }] },
    });
    const { container } = wrap(<Subs />);
    expect((await screen.findAllByText("$180")).length).toBeGreaterThan(0);
    expect(screen.getByText("price went up on 2026-08-01")).toBeInTheDocument();
    expect(screen.getByText("streamer and other streamer")).toBeInTheDocument();
    expect(await screen.findByText(/charged again on 2026-09-01/)).toBeInTheDocument();
    await clean(container);
  });

  it("the recap reads last month by default", async () => {
    const api = mockApi({
      "GET /home": { month: "2026-10" },
      "GET /categories": groups,
      "GET /months/2026-09/recap": { month: "2026-09", plan: 400000, income: 400000, spent: 300000, allocated: 0, unallocated: 25000, overspend_open: 0, savings_planned: 50000, savings_verified: 50000, ef_percent: 40, reviewed: 30, accuracy_pct: 92, goals: [], category_changes: [{ category_id: "groceries", this: 40000, last: 30000 }], biggest: [{ id: "b1", date: "2026-09-04", description: "TV", amount: 30000 }] },
      "GET /years/2026/review": { year: 2026, months: 9, income: 3600000, spent: 2700000, saved_pct: 25, overspend_months: 1, top_categories: [], biggest_month: "2026-03", quietest_month: "2026-06", goals_done: [] },
    });
    wrap(<Recap />);
    expect(await screen.findByText(/first guess was right 92%/)).toBeInTheDocument();
    expect(api.calls.some((c) => c.path === "/months/2026-09/recap")).toBe(true);
    expect(await screen.findByText(/1 month ended overspent/)).toBeInTheDocument();
  });

  it("turning an alert on saves it, and nothing is saved by looking", async () => {
    const api = mockApi({
      "GET /inbox": { items: [{ id: 1, alert_id: "overspend", title: "you are over", body: "by $25", severity: 1, created_at: "2026-10-05T10:00:00Z", read: false, held: false }], unread: 1 },
      "GET /alerts": { alerts: [{ id: "overspend", name: "overspent", group: "spending", severity: 1, unit: "", managed: false, enabled: false, threshold: 0, channels: [], digest: false }], quiet_hours: { from: 22, to: 7 } },
      "GET /alert-channels": { channels: [], kinds: ["ntfy", "email"] },
      "PUT /alerts/overspend": { alerts: [], quiet_hours: { from: 22, to: 7 } },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Alerts />);
    expect(await screen.findByText("you are over")).toBeInTheDocument();
    expect(api.calls.filter((c) => c.method !== "GET")).toHaveLength(0);
    await user.click(await screen.findByLabelText("overspent"));
    await waitFor(() => expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ enabled: true }));
    await clean(container);
  });

  it("a report runs only when asked, with the choices sent as they were set", async () => {
    const api = mockApi({
      "GET /reports/presets": { items: [{ id: "spending_by_category", name: "spending by category", spec: { metric: "spend", group_by: "category", from: "", to: "", query: "", limit: 0 } }] },
      "GET /reports/saved": { items: [] },
      "GET /reports/plan-history": { months: [] },
      "GET /reports/run?metric=spend&group_by=merchant&limit=12": { months: ["2026-10"], rows: [{ key: "cafe", label: "cafe", total: 12000, series: [12000] }], total: 12000, income: 0, spent: 12000, saved: 0, warnings: [] },
    });
    const user = userEvent.setup();
    wrap(<Reports />);
    await screen.findByText("make a report");
    expect(api.calls.some((c) => c.path.startsWith("/reports/run"))).toBe(false);
    await user.selectOptions(screen.getByLabelText("by"), "merchant");
    await user.click(screen.getByRole("button", { name: "show it" }));
    expect(await screen.findByText("cafe")).toBeInTheDocument();
  });
});

describe("receipts and import (S19.5, S19.6)", () => {
  it("a matched receipt cannot be split until every line has a category", async () => {
    const api = mockApi({
      "GET /receipts": { items: [{ id: "r1", filename: "r.jpg", mime: "image/jpeg", uploaded_at: "2026-10-01T10:00:00Z", merchant: "market", date: "2026-10-01", total: 5000, items: [], txn_id: "t1", match_state: "confirmed", suggested_txn_id: null, file_purged_at: null }] },
      "GET /receipts/r1": { receipt: { id: "r1", filename: "r.jpg", mime: "image/jpeg", uploaded_at: "2026-10-01T10:00:00Z", merchant: "market", date: "2026-10-01", total: 5000, items: [{ description: "apples", amount: 3000 }], txn_id: "t1", match_state: "confirmed", suggested_txn_id: null, file_purged_at: null }, candidates: [] },
      "GET /receipts/r1/proposal": { txn_id: "t1", items: [{ description: "apples", amount: 3000 }, { description: "soap", amount: 1500 }], missing: 2, extra: 500 },
      "GET /categories": groups,
      "POST /receipts/r1/apply": { event_id: 9 },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Receipts />);
    await user.click(await screen.findByRole("button", { name: /market/ }));
    const go = await screen.findByRole("button", { name: "split it" });
    expect(go).toBeDisabled();
    await user.selectOptions(screen.getByLabelText("category for apples"), "groceries");
    expect(go).toBeDisabled();
    await user.selectOptions(screen.getByLabelText("category for soap"), "dining_out");
    expect(go).toBeEnabled();
    await user.click(go);
    await waitFor(() => expect(api.calls.find((c) => c.path === "/receipts/r1/apply")?.body).toEqual({ items: [{ description: "apples", amount: 3000, category: "groceries" }, { description: "soap", amount: 1500, category: "dining_out" }] }));
    await clean(container);
  });

  it("the import wizard guesses columns, previews, maps their categories and applies with the map", async () => {
    const api = mockApi({
      "GET /accounts": { items: [{ id: "a1", name: "checking" }] },
      "GET /categories": groups,
      "POST /imports": { id: 7, status: "dry_run", filename: "x.csv", summary: { total: 2, add: 2, duplicates: 0, revive: 0, hidden: 0, skipped: 0 }, rows: [{ date: "2026-09-01", amount: -1200, description: "COFFEE", outcome: "add" }], skipped: [], categories: [{ label: "Groceries", count: 2, suggested: "groceries" }] },
      "POST /imports/7/apply": { event_id: 1, summary: {} },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Import />);
    await user.selectOptions(await screen.findByLabelText("into which account"), "a1");
    const csv = new File(["Date,Description,Amount,Category\n2026-09-01,COFFEE,-12.00,Groceries\n"], "x.csv", { type: "text/csv" });
    // jsdom's File has no text() in older versions
    if (!csv.text) Object.defineProperty(csv, "text", { value: async () => "Date,Description,Amount,Category\n2026-09-01,COFFEE,-12.00,Groceries\n" });
    await user.upload(screen.getByLabelText(/a csv, ofx/), csv);
    expect(await screen.findByText("2. which column is which")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "show me what would happen" }));
    expect(await screen.findByText(/2 new, 0 already here/)).toBeInTheDocument();
    const post = api.calls.find((c) => c.path === "/imports")!.body as { mapping: Record<string, unknown>; format: string };
    expect(post.format).toBe("csv");
    expect(post.mapping).toMatchObject({ date: "Date", description: "Description", amount: "Amount", category: "Category", has_header: true });
    await user.click(screen.getByRole("button", { name: "import 2" }));
    await waitFor(() => expect(api.calls.find((c) => c.path === "/imports/7/apply")?.body).toEqual({ category_map: { Groceries: "groceries" } }));
    expect(await screen.findByRole("button", { name: "undo this import" })).toBeInTheDocument();
    await clean(container);
  });

  it("reads a header and guesses the same columns the server would", () => {
    const { header, delimiter } = headerOf("Posted Date;Details;Debit;Credit;Transaction ID\n1;2;3;4;5");
    expect(delimiter).toBe(";");
    expect(guess(header)).toMatchObject({ date: "Posted Date", description: "Details", debit: "Debit", credit: "Credit", id: "Transaction ID" });
  });
});

import Split from "../screens/Split";

describe("splitting a transaction (S19.6)", () => {
  const txn = { id: "t1", account_id: "a", date: "2026-10-01", amount: -10000, description: "COSTCO", payee: "", pending: false, category_id: null, bucket: null, note: "", hidden: false, reviewed: false, month: "2026-10", tags: [] };
  const grp = [{ id: "sp", name: "spending", bucket: "spending", categories: [{ id: "groceries", name: "groceries" }, { id: "home_household", name: "household" }] }];

  it("saves only when the parts add up to the total, with the transaction's sign", async () => {
    const api = mockApi({ "GET /transactions/t1/split-suggestion": { suggestion: null }, "POST /transactions/t1/split": { transaction: {}, event_ids: [1] } });
    const user = userEvent.setup();
    wrap(<Split txn={txn} groups={grp} onDone={() => {}} />);
    const save = screen.getByRole("button", { name: "save the split" });
    await user.type(screen.getAllByLabelText(/^part/)[0], "70");
    await user.selectOptions(screen.getAllByLabelText("category")[0], "groceries");
    await user.type(screen.getAllByLabelText(/^part/)[1], "20");
    await user.selectOptions(screen.getAllByLabelText("category")[1], "home_household");
    expect(await screen.findByText(/still to place/)).toBeInTheDocument();
    expect(save).toBeDisabled();
    await user.clear(screen.getAllByLabelText(/^part/)[1]);
    await user.type(screen.getAllByLabelText(/^part/)[1], "30");
    expect(screen.getByText("it adds up")).toBeInTheDocument();
    await user.click(save);
    await waitFor(() => expect(api.calls.find((c) => c.method === "POST")?.body).toEqual({ parts: [{ amount: -7000, category_id: "groceries", note: "" }, { amount: -3000, category_id: "home_household", note: "" }] }));
  });

  it("offers the split you usually make, and uses it only when asked", async () => {
    mockApi({ "GET /transactions/t1/split-suggestion": { suggestion: { merchant: "costco", evidence: "70/30 groceries and household, 4 of 5 times", parts: [{ amount: -7000, category_id: "groceries" }, { amount: -3000, category_id: "home_household" }] } } });
    const user = userEvent.setup();
    wrap(<Split txn={txn} groups={grp} onDone={() => {}} />);
    expect(await screen.findByText(/you usually split costco/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "save the split" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "use that" }));
    expect(screen.getByRole("button", { name: "save the split" })).toBeEnabled();
  });
});
