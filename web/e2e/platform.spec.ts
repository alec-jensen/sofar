import { expect, test } from "@playwright/test";
import { clean, login } from "./helpers";

test("a shared note opens the add screen with the text filled in", async ({ page }) => {
  await login(page);
  await page.goto("/?title=Lunch&text=12.50%20at%20the%20deli");
  await expect(page).toHaveURL(/#\/add$/);
  await expect(page.getByLabel("what")).toHaveValue("Lunch 12.50 at the deli");
  await clean(page);
});

test("the app lock asks for the pin after the app has been away", async ({ page }) => {
  await login(page);
  await page.goto("/#/settings");
  await page.getByLabel("pin").fill("4821");
  await page.getByLabel(/lock the app/).check();
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await page.clock.fastForward(60_000);
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect(page.getByRole("dialog", { name: "locked" })).toBeVisible();
  await page.getByLabel("pin").fill("0000");
  await page.getByRole("button", { name: "unlock" }).click();
  await expect(page.getByText("that is not the pin.")).toBeVisible();
  await page.getByLabel("pin").fill("4821");
  await page.getByRole("button", { name: "unlock" }).click();
  await expect(page.getByRole("navigation", { name: "main" })).toBeVisible();
});

for (const screen of ["home", "review", "uncategorized", "cover", "owed", "money", "bills", "accounts", "rules", "activity", "insights", "settings", "buy"]) {
  test(`${screen} renders right-to-left without horizontal scrolling`, async ({ page }) => {
    await login(page);
    await page.evaluate(() => document.documentElement.setAttribute("dir", "rtl"));
    await page.goto(`/#/${screen}`);
    await page.evaluate(() => document.documentElement.setAttribute("dir", "rtl"));
    await page.waitForTimeout(600);
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    await clean(page);
  });
}
