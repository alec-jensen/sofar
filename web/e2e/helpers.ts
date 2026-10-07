import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

export async function login(page: Page) {
  await page.goto("/");
  await page.getByLabel("username").fill(process.env.SOFAR_E2E_USER ?? "demo");
  await page.locator("input[type=password]").first().fill(process.env.SOFAR_E2E_PASSWORD ?? "");
  await page.getByRole("button", { name: "sign in" }).click();
  await expect(page.getByRole("navigation", { name: "main" })).toBeVisible();
}

export async function clean(page: Page) {
  const r = await new AxeBuilder({ page }).disableRules(["color-contrast"]).analyze();
  expect(r.violations.map((v) => `${v.id}: ${v.nodes[0]?.html}`)).toEqual([]);
}
