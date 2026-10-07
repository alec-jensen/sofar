import { defineConfig } from "@playwright/test";

// Run against a server seeded with the demo data (see e2e/README.md). The
// browsers are a separate download: `npx playwright install chromium`.
export default defineConfig({
  testDir: "e2e",
  timeout: 30_000,
  retries: 0,
  use: { baseURL: process.env.SOFAR_E2E_URL ?? "http://localhost:8081", trace: "retain-on-failure" },
  projects: [{ name: "phone", use: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true } }, { name: "desktop", use: { viewport: { width: 1280, height: 800 } } }],
});
