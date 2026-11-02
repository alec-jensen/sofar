// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetCacheForTests, outboxList } from "../data/cache";
import { flush } from "../data/sync";
import { mockApi } from "../test/mockApi";
import { PrivacyProvider, ToastProvider, Money } from "./ui";
import Home from "../screens/Home";
import Review from "../screens/Review";
import Owed from "../screens/Owed";
import { Buy, Onboarding } from "../screens/Other";
import { Rules } from "../screens/Lists";
import { Cover, MoneyScreen, Uncategorized } from "../screens/Money";

const wrap = (ui: React.ReactNode) => render(<PrivacyProvider><ToastProvider>{ui}</ToastProvider></PrivacyProvider>);

async function noViolations(container: HTMLElement) {
  const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
  expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
}

const groups = { groups: [{ id: "sp_food", name: "food", bucket: "spending", categories: [{ id: "groceries", name: "groceries" }, { id: "dining_out", name: "dining out" }, { id: "fuel", name: "fuel" }] }] };
const txn = (id: string, desc: string, amount = -1500) => ({ id, account_id: "a", date: "2026-10-01", amount, description: desc, payee: "", pending: false, category_id: null, bucket: null, note: "", hidden: false, reviewed: false, month: "2026-10", tags: [] });
const item = (id: string, desc: string, cat: string | null, flags: string[] = []) => ({ transaction: txn(id, desc), group_key: desc.toLowerCase(), audit: false, suggestion: cat ? { category: cat, source: "rule", confidence: 0.95, reason: "you always file this here", rule_id: null, alternatives: [], flags } : null });

const home = (over: Record<string, unknown> = {}) => ({ month: "2026-10", spend_left: 385351, per_day: 15414, last_day_extra: 1, learning: false, partial: false, overcommitted: 0, uncategorized: 0, stale: false, data_as_of: null, unreviewed_count: 5, has_data: true, held_deposits: 0, plan_so_far: 0, plan_expected: 0, ...over });

beforeEach(async () => {
  await resetCacheForTests();
  location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("home", () => {
  it("shows the server's number, the per day figure and the next prompt, with no violations", async () => {
    mockApi({ "GET /home": home(), "GET /owed": { receivables: [], held: [], alerts: [] } });
    const { container } = wrap(<Home />);
    expect(await screen.findByText("$3,854", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(screen.getByText("about $154 a day")).toBeInTheDocument();
    expect(screen.getByText(/5 to look at/)).toBeInTheDocument();
    await noViolations(container);
  });

  it("says why there is no number yet while learning", async () => {
    mockApi({ "GET /home": home({ learning: true, spend_left: 0 }), "GET /owed": { receivables: [], held: [], alerts: [] } });
    wrap(<Home />);
    expect(await screen.findByText(/once a full month of paychecks is in/)).toBeInTheDocument();
  });

  it("an overspend is a prompt to choose, never a decision", async () => {
    mockApi({ "GET /home": home({ spend_left: -2500, unreviewed_count: 0 }), "GET /owed": { receivables: [], held: [], alerts: [] } });
    wrap(<Home />);
    expect(await screen.findByText("you are over by $25 this month")).toBeInTheDocument();
    expect(screen.getByText(/nothing is decided for you/)).toBeInTheDocument();
  });

  it("offline, it shows the saved number and says how old it is", async () => {
    const api = mockApi({ "GET /home": home(), "GET /owed": { receivables: [], held: [], alerts: [] } });
    wrap(<Home />);
    await screen.findByText("$3,854", {}, { timeout: 4000 });
    cleanup();
    api.state.offline = true;
    wrap(<Home />);
    expect(await screen.findByText("$3,854", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(await screen.findByText(/offline\. this number was saved/)).toBeInTheDocument();
  });

  it("privacy mode hides amounts until tapped", async () => {
    localStorage.setItem("sofar.privacy", "1");
    render(<PrivacyProvider><Money cents={12345} /></PrivacyProvider>);
    expect(screen.queryByText("$123")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: /amount hidden/ }));
    expect(screen.getByText("$123")).toBeInTheDocument();
    localStorage.removeItem("sofar.privacy");
  });
});

import { cleanup } from "@testing-library/react";

describe("review", () => {
  const routes = (queue: unknown[]) => ({ "GET /review/queue": { items: queue, total: queue.length }, "GET /categories": groups, "GET /sync/changes": { cursor: 1, full_resync: false, changed_subjects: [], changed_transactions: [], review_count: queue.length } });

  it("confirms the suggestion with one tap, with an undo that really cancels it", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = mockApi({ ...routes([item("t1", "KROGER", "groceries")]) , "POST /review/t1/confirm": { ok: true } });
    const { container } = wrap(<Review />);
    expect(await screen.findByTestId("review-card")).toBeInTheDocument();
    expect(screen.getByText("you always file this here")).toBeInTheDocument();
    await noViolations(container);
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    await user.click(screen.getByRole("button", { name: /confirm$/ }));
    expect(await screen.findByText("all caught up")).toBeInTheDocument(); // the card leaves with the swipe-out animation, then is gone
    await user.click(screen.getByRole("button", { name: "undo" }));
    expect(await screen.findByTestId("review-card")).toBeInTheDocument(); // and came back
    await act(async () => void vi.advanceTimersByTime(6000));
    expect(api.calls.filter((c) => c.method === "POST")).toHaveLength(0); // nothing was sent
    vi.useRealTimers();
  });

  it("sends a confirm with an idempotency key and the dwell time after the undo window", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const api = mockApi({ ...routes([item("t1", "KROGER", "groceries")]), "POST /review/t1/confirm": { ok: true } });
    wrap(<Review />);
    await screen.findByTestId("review-card");
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    await user.click(screen.getByRole("button", { name: /confirm$/ }));
    await act(async () => void vi.advanceTimersByTime(4500));
    await waitFor(() => expect(api.calls.some((c) => c.path === "/review/t1/confirm")).toBe(true));
    const sent = api.calls.find((c) => c.path === "/review/t1/confirm")!;
    expect(sent.key).toMatch(/.+/);
    expect(typeof (sent.body as { dwell_ms: number }).dwell_ms).toBe("number");
    vi.useRealTimers();
  });

  it("goes offline, queues five reviews, and delivers them on reconnect", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const items = [1, 2, 3, 4, 5].map((n) => item("t" + n, "SHOP " + n, "groceries"));
    const post: Record<string, unknown> = {};
    for (let n = 1; n <= 5; n++) post[`POST /review/t${n}/confirm`] = { ok: true };
    const api = mockApi({ ...routes(items), ...post });
    wrap(<Review />);
    await screen.findByTestId("review-card");
    api.state.offline = true;
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    for (let n = 0; n < 5; n++) {
      await user.click(await screen.findByRole("button", { name: /confirm$/ }));
      await act(async () => void vi.advanceTimersByTime(4500));
    }
    await waitFor(async () => expect(await outboxList()).toHaveLength(5));
    api.state.offline = false;
    expect(await flush()).toBe(5);
    expect(api.calls.filter((c) => c.method === "POST").map((c) => c.path)).toEqual([1, 2, 3, 4, 5].map((n) => `/review/t${n}/confirm`));
    vi.useRealTimers();
  });

  it("a card with no suggestion opens the picker, then asks how widely to learn", async () => {
    const api = mockApi({ ...routes([item("t1", "ZXQ HOLDINGS", null)]), "POST /review/t1/recategorize": { ok: true } });
    wrap(<Review />);
    await screen.findByTestId("review-card");
    expect(screen.getByRole("button", { name: /confirm$/ })).toBeDisabled();
    await userEvent.click(screen.getByRole("button", { name: /change/ }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "dining out" }));
    expect(within(dialog).getByText("how widely should it learn?")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /every time/ })).toHaveAttribute("aria-pressed", "true"); // the best guess is pre-selected
    await noViolations(dialog);
    await userEvent.click(within(dialog).getByRole("button", { name: "save" }));
    await waitFor(() => expect(screen.getByText("all caught up")).toBeInTheDocument());
    expect(api.calls.filter((c) => c.method === "POST")).toHaveLength(0); // held for the undo window
  });

  it("shows flags and offers to confirm a whole merchant at once", async () => {
    const api = mockApi({
      ...routes([item("t1", "CHEVRON", "fuel", ["unusual_amount"]), item("t2", "CHEVRON", "fuel")]),
      "POST /review/batch": { confirmed: ["t2"], outliers: ["t1"], prompts: [] },
    });
    wrap(<Review />);
    expect(await screen.findByText("unusual amount")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /confirm all 2 from chevron/ }));
    await waitFor(() => expect(api.calls.some((c) => c.path === "/review/batch")).toBe(true));
    expect(await screen.findByText(/were left for you because the amount looks unusual/)).toBeInTheDocument();
  });

  it("an empty queue says so calmly", async () => {
    mockApi(routes([]));
    wrap(<Review />);
    expect(await screen.findByText("all caught up")).toBeInTheDocument();
  });
});

describe("other screens", () => {
  it("owed to you shows waiting payments and receivables with aging, accessibly", async () => {
    mockApi({
      "GET /owed": { receivables: [{ id: "r1", counterparty_id: "c1", expense_id: "e1", amount: 1100, received: 0, status: "expected", overdue: true, age_days: 20, netted_now: false, expected_by: null }], held: [{ txn_id: "p1", state: "awaiting_expense", amount: 1100, description: "VENMO", grace_until: "2026-10-10", declared: false, suggestions: 0 }], alerts: [] },
      "GET /counterparties": { items: [{ id: "c1", name: "Dad", policy: "ask", aliases: [], profile: { paybacks: 3, median_lag_days: 2, median_share: 0.5, reliability: 1, mixed: false } }] },
    });
    const { container } = wrap(<Owed />);
    expect(await screen.findByText(/waiting for the matching expense to post/)).toBeInTheDocument();
    expect(screen.getAllByText(/Dad/).length).toBeGreaterThan(0);
    expect(screen.getByText("overdue")).toBeInTheDocument();
    await noViolations(container);
  });

  it("uncategorized shows the server's consequence line from the preview", async () => {
    mockApi({
      "GET /home": { month: "2026-10" },
      "GET /months/2026-10/pot": { month: "2026-10", uncategorized: 50000, allocated: 0, unallocated: 50000, suggestions: [] },
      "GET /goals": { items: [] },
      "POST /preview": { before: { spend_left: 100000 }, after: { spend_left: 100000 }, next_before: { spend_left: 0 }, next_after: { spend_left: 20000 } },
    });
    wrap(<Uncategorized />);
    await screen.findByText(/is not assigned to anything/);
    await userEvent.type(screen.getByLabelText("savings"), "200");
    expect(await screen.findByText(/next month's plan goes from \$0 to \$200/, {}, { timeout: 3000 })).toBeInTheDocument();
  });

  it("over-allocating warns but never refuses", async () => {
    mockApi({
      "GET /home": { month: "2026-10" },
      "GET /months/2026-10/pot": { month: "2026-10", uncategorized: 10000, allocated: 0, unallocated: 10000, suggestions: [] },
      "GET /goals": { items: [] },
    });
    wrap(<Uncategorized />);
    await screen.findByText(/is not assigned to anything/);
    await userEvent.type(screen.getByLabelText("savings"), "500");
    expect(await screen.findByText(/more than is uncategorized\. you can still do it/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "save" })).toBeEnabled();
  });

  it("cover offers sources and never discretionary", async () => {
    mockApi({ "GET /overspends": { items: [{ month: "2026-10", gross: 18000, covers: 0, open: 18000, prompt: true, passive: false }] }, "GET /goals": { items: [] } });
    const { container } = wrap(<Cover />);
    expect(await screen.findByText(/where should it come from\?/)).toBeInTheDocument();
    expect(screen.queryByLabelText("discretionary")).toBeNull();
    expect(screen.getByLabelText("savings")).toBeInTheDocument();
    await noViolations(container);
  });

  it("money shows the emergency fund and goals with progress", async () => {
    mockApi({
      "GET /goals": { items: [{ id: "g1", name: "new laptop", target: 200000, monthly: 20000, derived_date: "2027-04", target_date: null, balance: 50000, paused: false, done: false, borrowed: false }] },
      "GET /settings/ef": { months: 3, target: 300000, balance: 150000, line: 10000, target_override: null },
      "GET /rollover/checklist": { month: "2026-10", items: [], planned: 0, verified: 0, remaining: 0 },
    });
    const { container } = wrap(<MoneyScreen />);
    expect(await screen.findByText(/new laptop/)).toBeInTheDocument();
    expect(screen.getByRole("progressbar", { name: "emergency fund" })).toHaveAttribute("aria-valuenow", "50");
    await noViolations(container);
  });

  it("should i buy this names the source that would be hit, and says it changes nothing", async () => {
    mockApi({ "GET /home/can-afford?amount=90000": { amount: 90000, fits: false, spend_left_before: 40000, spend_left_after: -50000, overspend: 50000, source: "savings", per_day_after: 0 } });
    const { container } = wrap(<Buy />);
    await userEvent.type(screen.getByLabelText("how much is it?"), "900");
    await userEvent.click(screen.getByRole("button", { name: "check" }));
    expect(await screen.findByText(/over by \$500/)).toBeInTheDocument();
    expect(screen.getByText(/most likely come from savings/)).toBeInTheDocument();
    expect(screen.getByText(/it changes nothing/)).toBeInTheDocument();
    await noViolations(container);
  });

  it("rules previews before it changes anything", async () => {
    const api = mockApi({
      "GET /rules": { items: [] }, "GET /categories": groups, "GET /categorization/accuracy": { total: 0, accepted: 0, first_pass: 0, trend: [], worst_merchants: [] }, "GET /rules/health": { items: [] },
      "POST /rules/preview": { matches: 4, changes: 3, changes_reviewed: 1 },
    });
    wrap(<Rules />);
    await userEvent.click(await screen.findByRole("button", { name: "add a rule" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("when the merchant contains"), "torchys");
    await userEvent.selectOptions(within(dialog).getByLabelText("set the category to"), "dining_out");
    await userEvent.click(within(dialog).getByRole("button", { name: "preview" }));
    expect(await within(dialog).findByText(/would change 3, 1 already reviewed/)).toBeInTheDocument();
    expect(api.calls.some((c) => c.path === "/rules" && c.method === "POST")).toBe(false);
  });

  it("S19.7 onboarding is resumable and skippable", async () => {
    mockApi({ "GET /connections": { items: [] } });
    const { unmount } = wrap(<Onboarding />);
    expect(await screen.findByText(/step 1 of 8/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "skip" }));
    expect(await screen.findByText(/step 2 of 8/)).toBeInTheDocument();
    unmount();
    mockApi({ "GET /accounts": { items: [] } });
    wrap(<Onboarding />);
    expect(await screen.findByText(/step 2 of 8/)).toBeInTheDocument(); // it remembered
    localStorage.removeItem("sofar.onboarding");
  });
});
