// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetCacheForTests } from "../data/cache";
import { mockApi } from "../test/mockApi";
import { PrivacyProvider, ToastProvider } from "./ui";
import Palette from "./Palette";
import Search from "../screens/Search";

const wrap = (ui: React.ReactNode) => render(<PrivacyProvider><ToastProvider>{ui}</ToastProvider></PrivacyProvider>);
async function noViolations(container: HTMLElement) {
  const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
  expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
}
const groups = { groups: [{ id: "sp", name: "food", bucket: "spending", categories: [{ id: "dining_out", name: "dining out" }] }] };
const t = (id: string, d: string, amount: number) => ({ id, account_id: "a", date: "2026-10-02", amount, description: d, payee: "", pending: false, category_id: null, bucket: null, note: "", hidden: false, reviewed: false, month: "2026-10", tags: [] });

beforeEach(async () => {
  await resetCacheForTests();
  location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("search and bulk edit", () => {
  it("finds, shows totals and warnings, previews a bulk change, applies it and offers undo", async () => {
    const api = mockApi({
      "GET /categories": groups,
      "GET /saved-searches?counts=true": { items: [{ id: "s1", name: "coffee runs", query: "coffee", kind: "list", on_dashboard: false, count: 3 }] },
      "GET /search?limit=50&q=coffee": { items: [t("1", "COFFEE SHOP", -450), t("2", "COFFEE SHOP", -500)], count: 2, spent: 950, received: 0, warnings: [] },
      "POST /transactions/bulk": (init?: RequestInit) => (JSON.parse(String(init?.body)).dry_run ? { changed: 2, skipped: 0, dry_run: true } : { changed: 2, skipped: 0, event_id: 77 }),
      "POST /events/77/undo": { event_id: 78 },
    });
    const { container } = wrap(<Search />);
    expect(await screen.findByRole("button", { name: /coffee runs · 3/ })).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("search transactions"), "coffee{Enter}");
    expect(await screen.findByText(/2 matches/)).toBeInTheDocument();
    expect(screen.getByText(/spent/)).toBeInTheDocument();
    await noViolations(container);

    await userEvent.click(screen.getByLabelText("select all shown"));
    expect(screen.getByText("2 selected")).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText("category"), "dining_out");
    await userEvent.click(screen.getByRole("button", { name: "preview" }));
    expect(await screen.findByText(/this changes 2 transactions/)).toBeInTheDocument();
    expect(api.calls.filter((c) => c.path === "/transactions/bulk" && (c.body as { dry_run?: boolean }).dry_run)).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: "apply" }));
    expect(await screen.findByText("changed 2")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "undo" }));
    await waitFor(() => expect(api.calls.some((c) => c.path === "/events/77/undo")).toBe(true));
  });

  it("an unreadable filter is explained, never silently everything", async () => {
    mockApi({
      "GET /categories": groups,
      "GET /saved-searches?counts=true": { items: [] },
      "GET /search?limit=50&q=amount%3Asoon": { items: [], count: 0, spent: 0, received: 0, warnings: ["amount:soon could not be read"] },
    });
    wrap(<Search />);
    await userEvent.type(screen.getByLabelText("search transactions"), "amount:soon{Enter}");
    expect(await screen.findByText("amount:soon could not be read")).toBeInTheDocument();
    expect(screen.getByText("nothing matches")).toBeInTheDocument();
  });
});

describe("command palette", () => {
  it("opens with ctrl+k, filters, and goes to a screen with the keyboard alone", async () => {
    const { container } = wrap(<Palette />);
    expect(screen.queryByRole("dialog")).toBeNull();
    await userEvent.keyboard("{Control>}k{/Control}");
    const box = await screen.findByLabelText("type a command or a search");
    await noViolations(container);
    await userEvent.type(box, "owed");
    await userEvent.keyboard("{Enter}");
    expect(location.hash).toBe("#/owed");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("anything typed can become a search, and escape closes", async () => {
    wrap(<Palette />);
    await userEvent.keyboard("/");
    await userEvent.type(await screen.findByLabelText("type a command or a search"), "kroger amount:>50{Enter}");
    expect(location.hash).toBe("#/search/kroger%20amount%3A%3E50");
    await userEvent.keyboard("/");
    await screen.findByRole("dialog");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("g then a letter jumps, and typing in a field does not", async () => {
    wrap(
      <>
        <Palette />
        <input aria-label="x" />
      </>,
    );
    await userEvent.keyboard("gr");
    expect(location.hash).toBe("#/review");
    location.hash = "";
    await userEvent.type(screen.getByLabelText("x"), "gm");
    expect(location.hash).toBe("");
  });
});
