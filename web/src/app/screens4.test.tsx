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
import { Debts } from "../screens/Planning";
import Holdings from "../screens/Holdings";
import Orders from "../screens/Orders";
import Dashboard from "../screens/Dashboard";
import Home from "../screens/Home";
import Grove from "../play/Grove";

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

const groups = { groups: [{ id: "sp", name: "spending", bucket: "spending", categories: [{ id: "groceries", name: "groceries" }, { id: "gift_other", name: "gifts" }] }] };
const home = { month: "2026-10", spend_left: 385351, per_day: 15414, last_day_extra: 1, learning: false, partial: false, overcommitted: 0, uncategorized: 5000, stale: false, data_as_of: null, unreviewed_count: 0, has_data: true, held_deposits: 0, plan_so_far: 0, plan_expected: 0 };

beforeEach(async () => {
  await resetCacheForTests();
  location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("debt schedule, investments, order history, home layout, badge backfill", () => {
  it("a loan schedule opens month by month", async () => {
    mockApi({
      "GET /debts": { items: [{ id: "d1", name: "car", apr_bp: 600, minimum: 30000, balance: 900000, paid_off_on: null }] },
      "GET /debts/plan?extra=0": { goal_extra: 0, plans: [] },
      "GET /debts/d1/schedule?extra=0": { payment: 30000, total_interest: 90000, rows: [{ n: 1, month: { Y: 2026, M: 11 }, payment: 30000, interest: 4500, principal: 25500, balance: 874500 }] },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Debts />);
    await user.click(await screen.findByRole("button", { name: "schedule" }));
    expect(await screen.findByText("2026-11")).toBeInTheDocument();
    expect(screen.getByText(/in interest over 1 months/)).toBeInTheDocument();
    await clean(container);
  });

  it("holdings are typed in with shares as millionths and shown beside the balance, flagged when they disagree", async () => {
    const api = mockApi({
      "GET /accounts": { items: [{ id: "a1", name: "brokerage", display_name: "", kind: "tracked" }, { id: "a2", name: "checking", display_name: "", kind: "budget" }] },
      "GET /accounts/a1/holdings": { balance: 1000000, balance_as_of: "2026-10-01", holdings_total: 1500000, holdings_disagree: true, positions: [{ symbol: "VTI", shares_e6: 2500000, market_value: 1500000, cost_basis: 1200000, price_e4: null, as_of: "2026-10-01", source: "manual", basis: 1200000, gain: 300000, gain_bp: 2500, allocation_bp: 10000 }], total_basis: 1200000, total_gain: 300000, contributions: 800000, growth: 200000 },
      "PUT /accounts/a1/holdings/VTI": { balance: 0 },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Holdings />);
    await user.selectOptions(await screen.findByLabelText("account"), "a1");
    expect(await screen.findByText(/do not match the account balance/)).toBeInTheDocument();
    expect(screen.getByText("2.5")).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "checking" })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("symbol"), "vti");
    await user.type(screen.getByLabelText("shares"), "2.5");
    await user.type(screen.getByLabelText("worth now"), "15000");
    await user.click(screen.getByRole("button", { name: "save" }));
    await waitFor(() => expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ shares_e6: 2500000, market_value: 1500000, cost_basis: null }));
    await clean(container);
  });

  it("order lines that add up to a charge are split by item, one category each", async () => {
    const api = mockApi({
      "POST /orders/import": { lines: 3, new: 3 },
      "POST /orders/match": { matches: [{ txn_id: "t1", date: "2026-09-02", amount: -4500, description: "AMZN MKTP", lines: [{ id: 1, order_id: "o1", date: "2026-09-01", title: "usb cable", amount: 1500 }, { id: 2, order_id: "o1", date: "2026-09-01", title: "book", amount: 3000 }], orders: ["o1"], ambiguous: false }] },
      "POST /orders/charges/t1/choose": { txn_id: "t1", items: [] },
      "GET /orders/charges/t1/proposal": { txn_id: "t1", items: [{ description: "usb cable", amount: 1500 }, { description: "book", amount: 3000 }], missing: 2, extra: 0 },
      "GET /categories": groups,
      "POST /orders/charges/t1/apply": { event_id: 3 },
    });
    const user = userEvent.setup();
    wrap(<Orders />);
    await user.click(screen.getByRole("button", { name: "find them" }));
    await user.click(await screen.findByRole("button", { name: "split by item" }));
    const go = await screen.findByRole("button", { name: "split the charge" });
    expect(go).toBeDisabled();
    await user.selectOptions(screen.getByLabelText("category for usb cable"), "gift_other");
    await user.selectOptions(screen.getByLabelText("category for book"), "groceries");
    await user.click(go);
    await waitFor(() => expect(api.calls.find((c) => c.path === "/orders/charges/t1/apply")?.body).toEqual({ items: [{ description: "usb cable", amount: 1500, category: "gift_other" }, { description: "book", amount: 3000, category: "groceries" }] }));
  });

  it("the home screen follows the layout: a hidden hero stays hidden, net worth appears when added", async () => {
    mockApi({
      "GET /home": home,
      "GET /owed": { receivables: [], held: [], alerts: [] },
      "GET /dashboard": { kinds: [], cards: [{ kind: "hero", ref: "", enabled: false }, { kind: "net_worth", ref: "", enabled: true }, { kind: "pot", ref: "", enabled: false }] },
      "GET /net-worth": { total: 1500000, home_currency: "USD" },
    });
    wrap(<Home />);
    expect(await screen.findByText("$15,000")).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "safe to spend" })).not.toBeInTheDocument();
    expect(screen.queryByText("uncategorized")).not.toBeInTheDocument();
  });

  it("the layout editor saves the order and what is on, and says it changes no number", async () => {
    const api = mockApi({
      "GET /dashboard": { kinds: [], cards: [{ kind: "hero", ref: "", enabled: true }, { kind: "goals", ref: "", enabled: false }] },
      "PUT /dashboard": { cards: [] },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Dashboard />);
    await user.click(await screen.findByRole("checkbox", { name: /goals/ }));
    await user.click(screen.getByRole("button", { name: "move goals up" }));
    await user.click(screen.getByRole("button", { name: "save layout" }));
    await waitFor(() => expect(api.calls.find((c) => c.method === "PUT")?.body).toEqual({ cards: [{ kind: "goals", ref: "", enabled: true }, { kind: "hero", ref: "", enabled: true }] }));
    expect(screen.getByText(/no number changes/)).toBeInTheDocument();
    await clean(container);
  });

  it("the grove offers the one-time badge backfill when there is something to add, and says it is badges only", async () => {
    const api = mockApi({
      "GET /play": { level: "full", settings: { level: "full", components: { grove: true }, intensity: 2, taper: true, notifications: false, tended_week_days: 4, rest_until: null }, backfill_available: true },
      "POST /play/backfill": { granted: ["money_goal_done", "explorer_import"] },
    });
    const user = userEvent.setup();
    wrap(<Grove />);
    expect(await screen.findByText(/badges only, never growth/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "add those badges" }));
    await waitFor(() => expect(api.calls.find((c) => c.path === "/play/backfill")?.body).toEqual({ confirm: true }));
  });
});
