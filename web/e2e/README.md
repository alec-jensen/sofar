# end-to-end checks

These run in a real browser against a running sofar with demo data.

1. Start a throwaway server (never your real database): `DATABASE_URL=... SOFAR_ENV=development SOFAR_ORIGIN=http://localhost:8081 SOFAR_ADDR=127.0.0.1:8081 SOFAR_SETUP_KEY=... SOFAR_ENCRYPTION_KEY=... go run ./cmd/sofar serve`
2. Seed it: the demo user is `demo` with the password in `SOFAR_E2E_PASSWORD`; transactions come from the seed script in the session notes (a month of reviewed history and five waiting items).
3. `npm run e2e` (needs `npx playwright install chromium` once; that download is not from a package registry, so it needs the owner's okay).

Every spec runs axe and fails on any violation.
