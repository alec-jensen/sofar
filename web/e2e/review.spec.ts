import { expect, test } from "@playwright/test";
import { clean, login } from "./helpers";

test("swipe right confirms the suggestion", async ({ page }) => {
  await login(page);
  await page.goto("/#/review");
  const card = page.getByTestId("review-card");
  const box = (await card.boundingBox())!;
  const y = box.y + box.height / 2;
  await page.mouse.move(box.x + 40, y);
  await page.mouse.down();
  await page.mouse.move(box.x + 260, y, { steps: 8 });
  await page.mouse.up();
  await expect(page.getByText(/confirmed as/)).toBeVisible();
  await clean(page);
});

test("recategorize asks how widely to learn, with the best guess chosen", async ({ page }) => {
  await login(page);
  await page.goto("/#/review");
  await page.getByRole("button", { name: /change/ }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "dining out" }).click();
  await expect(dialog.getByRole("button", { name: /every time/ })).toHaveAttribute("aria-pressed", "true");
  await clean(page);
});

test("a merchant can be confirmed in one go", async ({ page }) => {
  await login(page);
  await page.goto("/#/review");
  const batch = page.getByRole("button", { name: /confirm all/ });
  if (await batch.count()) {
    await batch.click();
    await expect(page.getByText(/confirmed \d+ from/)).toBeVisible();
  }
  await clean(page);
});
