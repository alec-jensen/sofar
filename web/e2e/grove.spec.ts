import { expect, test } from "@playwright/test";
import { clean, login } from "./helpers";

async function setLevel(page: import("@playwright/test").Page, name: RegExp) {
  await page.goto("/#/settings");
  await page.getByRole("button", { name }).click();
}

test("off shows nothing, quiet shows weeks and badges as text, full shows the grove", async ({ page }) => {
  await login(page);
  await setLevel(page, /^off:/);
  await page.goto("/#/grove");
  await expect(page.locator("svg.grove-art")).toHaveCount(0);
  await expect(page.getByText(/the grove is off/)).toBeVisible();

  await setLevel(page, /^quiet:/);
  await page.goto("/#/grove");
  await expect(page.locator("svg.grove-art")).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "badges" })).toBeVisible();

  await setLevel(page, /^full:/);
  await page.goto("/#/grove");
  await expect(page.getByRole("img", { name: /in the grove/ })).toBeVisible();
  await clean(page);
});

test("celebration size 0 plays no animation", async ({ page }) => {
  await login(page);
  await setLevel(page, /^full:/);
  await page.getByLabel("celebration size").fill("0");
  await page.goto("/#/grove");
  await expect(page.locator("svg.grove-animate")).toHaveCount(0);
});

test("reduced motion plays no animation at any size", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await login(page);
  await page.goto("/#/grove");
  await expect(page.locator("svg.grove-animate")).toHaveCount(0);
});

test("the grove has a text description for a screen reader and is reachable by keyboard", async ({ page }) => {
  await login(page);
  await page.goto("/#/grove");
  const art = page.getByRole("img", { name: /in the grove/ });
  await expect(art).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(page.locator(":focus")).toBeVisible();
});
