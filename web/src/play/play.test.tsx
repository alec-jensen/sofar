// @vitest-environment jsdom
import "fake-indexeddb/auto";
import { render, screen, waitFor } from "@testing-library/react";
import axe from "axe-core";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetCacheForTests } from "../data/cache";
import { mockApi } from "../test/mockApi";
import { PrivacyProvider, ToastProvider } from "../app/ui";
import Grove, { PlayDial } from "./Grove";
import { PLAY, lint } from "./copy";

const wrap = (ui: React.ReactNode) => render(<PrivacyProvider><ToastProvider>{ui}</ToastProvider></PrivacyProvider>);
async function noViolations(container: HTMLElement) {
  const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
  expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
}

const settings = (over: Record<string, unknown> = {}) => ({ level: "full", components: {}, intensity: 2, taper: true, notifications: false, tended_week_days: 4, rest_until: null, ...over });
const grove = {
  season: "autumn", health: "getting", level: 1, level_name: "sprout", growth: 120, next_level_at: 300, growth_ring: 3,
  trees: [{ id: "a", name: "laptop", percent: 100, stage: "mature", plaque: "laptop" }, { id: "b", name: "trip", percent: 40, stage: "pruned" }],
  greenhouse: { percent: 50, months_cover: 1, regrowing: false }, flower_patch_pct: 40, seed_beds: [], hedge: 2, seeds_waiting: true, sprouts: 1, clearing_pct: null,
  description: "it is autumn in the grove. level 2, sprout. 2 trees growing, 1 fully grown.",
};
const overview = (over: Record<string, unknown> = {}) => ({
  level: "full", settings: settings(), growth: 120, streak: { streak: 3, longest: 3, freezes: 1, tended_weeks: 3 },
  week: { start: "2026-10-05", tended_days: 2, needed: 4, resting: false, text: "this week is still open." },
  quests: [{ kind: "plant_pot", title: "plant the uncategorized", state: "open", user_defined: false }],
  awards: [{ key: "teach_first", family: "teaching", title: "first merchant taught", evidence: "earned oct 2026: you taught sofar its first merchant", secret: false }],
  fluency: { tier: "getting", text: "sofar is getting to know you.", first_pass_accuracy: 78, caught: 4 }, grove, ...over,
});

beforeEach(async () => {
  await resetCacheForTests();
});
afterEach(() => vi.unstubAllGlobals());

describe("the grove", () => {
  it("shows the grove, a text description, the week, quests and badges with their evidence, with no violations", async () => {
    mockApi({ "GET /play": overview() });
    const { container } = wrap(<Grove />);
    expect(await screen.findByText("plant the uncategorized")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: /it is autumn in the grove/ })).toBeInTheDocument();
    expect(screen.getByText(/earned oct 2026/)).toBeInTheDocument();
    expect(screen.getByText("this week is still open.")).toBeInTheDocument();
    await noViolations(container);
  });

  it("with the grove off, nothing but the plain note appears", async () => {
    mockApi({ "GET /play": { level: "off", settings: settings({ level: "off" }), text: "the grove is off. nothing is being tracked." } });
    const { container } = wrap(<Grove />);
    expect(await screen.findByText("the grove is off. nothing is being tracked.")).toBeInTheDocument();
    expect(container.querySelector("svg.grove-art")).toBeNull();
    expect(screen.queryByText(PLAY.quests)).toBeNull();
  });

  it("T10: at celebration size 0 nothing animates, and neither does reduced motion", async () => {
    mockApi({ "GET /play": overview({ settings: settings({ intensity: 0 }) }) });
    const { container, unmount } = wrap(<Grove />);
    await screen.findByText("plant the uncategorized");
    expect(container.querySelector("svg.grove-art")?.classList.contains("grove-animate")).toBe(false);
    unmount();
    await resetCacheForTests();
    // size 2 animates, unless the device asks for reduced motion
    mockApi({ "GET /play": overview() });
    const on = wrap(<Grove />);
    await screen.findByText("plant the uncategorized");
    expect(on.container.querySelector("svg.grove-art")?.classList.contains("grove-animate")).toBe(true);
    on.unmount();
    await resetCacheForTests();
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q.includes("reduce"), media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false, onchange: null }));
    mockApi({ "GET /play": overview() });
    const reduced = wrap(<Grove />);
    await screen.findByText("plant the uncategorized");
    expect(reduced.container.querySelector("svg.grove-art")?.classList.contains("grove-animate")).toBe(false);
  });

  it("the dial offers off, quiet and full, and reset asks first", async () => {
    mockApi({ "GET /play": overview() });
    const { container } = wrap(<PlayDial />);
    expect(await screen.findByRole("button", { name: PLAY.dialQuiet })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: PLAY.reset })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: PLAY.resetConfirm })).toBeNull();
    await noViolations(container);
  });
});

describe("the copy lint", () => {
  it("T9: every client string passes, and the lint catches what it should", () => {
    for (const s of Object.values(PLAY)) expect(lint(s), s).toEqual([]);
    for (const bad of ["you failed", "streak broken", "you lost it", "a missed day", "you are behind", "nice!", "Hello"]) expect(lint(bad), bad).not.toEqual([]);
  });
});

describe("the review-complete moment (S19.25)", () => {
  it("does not move at intensity 0, and grows at intensity 2", async () => {
    const { Celebrate } = await import("./Celebrate");
    const run = async (intensity: number) => {
      mockApi({ "GET /play": { level: "full", settings: { intensity } } });
      const { container, unmount } = render(<Celebrate>all caught up</Celebrate>);
      await waitFor(() => expect(container.querySelector("[data-celebration]")?.getAttribute("data-celebration")).toBe(String(intensity)));
      const cls = container.firstElementChild!.className;
      unmount();
      return cls;
    };
    expect(await run(0)).toBe("celebrate-none");
    expect(await run(2)).toBe("celebrate celebrate-2");
  });
});
