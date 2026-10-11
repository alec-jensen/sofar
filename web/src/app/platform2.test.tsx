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
import Access from "../screens/Access";
import Data from "../screens/Data";

const wrap = (ui: React.ReactNode) =>
  render(
    <PrivacyProvider>
      <ToastProvider>
        <StepUpProvider>{ui}</StepUpProvider>
      </ToastProvider>
    </PrivacyProvider>,
  );

const refusal = () => new Response(JSON.stringify({ error: { code: "step_up_required", message: "Please confirm your password to continue." } }), { status: 403 });

const base = {
  "GET /tokens": { items: [] },
  "GET /webhooks": { items: [], events: ["sync.completed", "alert.created"] },
  "GET /passkeys": { items: [] },
  "GET /sessions": { items: [{ id: "s1", created_at: "2026-10-01T10:00:00Z", last_seen_at: "2026-10-05T10:00:00Z", user_agent: "firefox", ip_hint: "", current: true }] },
  "GET /security/login-history?limit=20": { items: [{ at: "2026-10-05T10:00:00Z", kind: "password", new_device: true }] },
  "GET /audit": { items: [{ id: 1, at: "2026-10-05T10:00:00Z", actor: "owner", action: "token_created" }] },
};

beforeEach(async () => {
  await resetCacheForTests();
  location.hash = "";
});
afterEach(() => vi.unstubAllGlobals());

describe("access and security (S19.18, S19.19)", () => {
  it("asks for the password when the server wants it, then makes the token and shows the secret once", async () => {
    let attempts = 0;
    const api = mockApi({
      ...base,
      "POST /tokens": () => (attempts++ === 0 ? refusal() : { token: "sofar_secret_value", item: { id: "t1" }, note: "once" }),
      "POST /security/step-up": { ok: true, valid_for_seconds: 300 },
    });
    const user = userEvent.setup();
    const { container } = wrap(<Access />);
    await screen.findByText("no tokens yet");
    await user.type(screen.getByLabelText("name"), "my script");
    await user.click(screen.getByRole("button", { name: "make token" }));
    const dialog = await screen.findByRole("dialog", { name: "confirm it is you" });
    await user.type(await screen.findByLabelText("password"), "hunter two");
    await user.click(screen.getByRole("button", { name: "confirm" }));
    expect(await screen.findByLabelText("the secret")).toHaveTextContent("sofar_secret_value");
    expect(dialog).not.toBeInTheDocument();
    const posts = api.calls.filter((c) => c.method === "POST").map((c) => c.path);
    expect(posts).toEqual(["/tokens", "/security/step-up", "/tokens"]);
    expect(api.calls.find((c) => c.path === "/security/step-up")?.body).toEqual({ password: "hunter two" });
    // the secret goes away once the owner says they have it
    await user.click(screen.getByRole("button", { name: "i have it" }));
    expect(screen.queryByLabelText("the secret")).not.toBeInTheDocument();
    const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
    expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
  });

  it("a cancelled confirmation leaves nothing made", async () => {
    const api = mockApi({ ...base, "POST /tokens": () => refusal() });
    const user = userEvent.setup();
    wrap(<Access />);
    await screen.findByText("no tokens yet");
    await user.type(screen.getByLabelText("name"), "x");
    await user.click(screen.getByRole("button", { name: "make token" }));
    await screen.findByRole("dialog", { name: "confirm it is you" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(api.calls.filter((c) => c.path === "/tokens" && c.method === "POST")).toHaveLength(1);
    expect(screen.queryByLabelText("the secret")).not.toBeInTheDocument();
  });

  it("flags a sign-in from a new device and offers the panic lock only after a second tap", async () => {
    mockApi(base);
    const user = userEvent.setup();
    wrap(<Access />);
    expect(await screen.findByText("new device")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "panic lock" }));
    expect(screen.getByText(/signs out every device and revokes every token/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "lock everything" })).toBeInTheDocument();
  });
});

describe("your data (S17, S19.5)", () => {
  const sched = { enabled: false, every: "daily", keep: 7, passphrase_set: false, kind: "local", allow_private: false, secret_set: false, last_ok: false };

  it("deleting everything needs the typed phrase before the button works", async () => {
    mockApi({ "GET /backup/schedule": sched });
    const user = userEvent.setup();
    const { container } = wrap(<Data />);
    await user.click(await screen.findByRole("button", { name: "delete everything" }));
    const go = screen.getAllByRole("button", { name: "delete everything" }).find((b) => b.className.includes("primary"))!;
    expect(go).toBeDisabled();
    await user.type(screen.getByLabelText("type it here"), "wipe everythin");
    expect(go).toBeDisabled();
    await user.type(screen.getByLabelText("type it here"), "g");
    expect(go).toBeEnabled();
    const r = await axe.run(container, { rules: { "color-contrast": { enabled: false }, region: { enabled: false } } });
    expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
  });

  it("the backup passphrase has to be long enough before download is offered", async () => {
    mockApi({ "GET /backup/schedule": sched });
    const user = userEvent.setup();
    wrap(<Data />);
    const button = await screen.findByRole("button", { name: "download backup" });
    expect(button).toBeDisabled();
    await user.type(screen.getByLabelText(/passphrase \(at least 8/), "a long passphrase");
    expect(button).toBeEnabled();
  });

  it("saves a schedule and never sends a secret that was left empty as a blank over the saved one", async () => {
    const api = mockApi({ "GET /backup/schedule": { ...sched, enabled: true, passphrase_set: true, kind: "local", path: "/backups" }, "PUT /backup/schedule": { ...sched } });
    const user = userEvent.setup();
    wrap(<Data />);
    await screen.findByDisplayValue("/backups");
    await user.click(screen.getByRole("button", { name: "save" }));
    await waitFor(() => expect(api.calls.some((c) => c.method === "PUT")).toBe(true));
    const body = api.calls.find((c) => c.method === "PUT")!.body as { passphrase: string; target: { path: string } };
    expect(body.passphrase).toBe("");
    expect(body.target.path).toBe("/backups");
  });
});
