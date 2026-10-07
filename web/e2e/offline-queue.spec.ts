import { expect, test } from "@playwright/test";
import { clean, login } from "./helpers";

test("go offline, review 5 items, reconnect, and the server has them", async ({ page, context }) => {
  await login(page);
  await page.goto("/#/review");
  await expect(page.getByTestId("review-card")).toBeVisible();
  await clean(page);
  await context.setOffline(true);
  for (let i = 0; i < 5; i++) {
    await page.getByRole("button", { name: /confirm$/ }).click();
    await page.waitForTimeout(4300); // the undo window
  }
  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event("online")));
  await expect.poll(async () => (await (await page.request.get("/api/v1/sync/changes")).json()).review_count, { timeout: 15_000 }).toBe(0);
});
